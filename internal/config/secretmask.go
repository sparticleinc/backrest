package config

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"google.golang.org/protobuf/proto"
)

// Masking of credentials in configs that are sent to the UI.
//
// Every masked value has the form "********<digest>" where the digest is a keyed hash of the
// secret. When the UI sends the config back, the digest identifies which stored secret the mask
// stands for, regardless of whether hooks, env vars etc. were reordered, renamed or removed in the
// meantime. A mask that matches no stored secret is an error; it must never be saved.
//
// The key is random per process, so digests can not be used to guess secrets offline. The
// consequence is that a page loaded before a restart must be reloaded before it can save.
//
// visitConfigSecrets is the only place that lists the sensitive fields. Masking and restoring both
// use it, so a field added there can not be masked without also being restored.

const (
	userPasswordMask = "********"
	maskPrefix       = "********"
	maskDigestLen    = 16
)

// ErrUnresolvedMask is returned when a masked value sent by a client does not match a stored secret.
var ErrUnresolvedMask = errors.New("masked value does not match any stored secret, reload the page and try again or enter the actual value")

var (
	maskKey     = newMaskKey()
	maskPattern = regexp.MustCompile(fmt.Sprintf(`\*{8}[0-9a-f]{%d}`, maskDigestLen))
)

func newMaskKey() []byte {
	key := make([]byte, sha256.Size)
	if _, err := rand.Read(key); err != nil {
		panic(fmt.Sprintf("generate mask key: %v", err))
	}
	return key
}

// secretFn maps the value of a sensitive field to its replacement. kind separates fields from each
// other, a mask is only valid in a field of the kind it was created for.
type secretFn func(kind, value string) (string, error)

func maskSecret(kind, value string) (string, error) {
	mac := hmac.New(sha256.New, maskKey)
	mac.Write([]byte(kind + "\x00" + value))
	return maskPrefix + hex.EncodeToString(mac.Sum(nil))[:maskDigestLen], nil
}

// secretRestorer resolves masks back to the secrets it has learned.
type secretRestorer struct {
	secrets map[string]string
}

func newSecretRestorer() *secretRestorer {
	return &secretRestorer{secrets: make(map[string]string)}
}

func (r *secretRestorer) learn(kind, value string) (string, error) {
	mask, err := maskSecret(kind, value)
	if err != nil {
		return "", err
	}
	r.secrets[kind+"\x00"+mask] = value
	return value, nil // leave the source unchanged
}

func (r *secretRestorer) restore(kind, value string) (string, error) {
	if secret, ok := r.secrets[kind+"\x00"+value]; ok {
		return secret, nil
	}
	if value == maskPrefix || maskPattern.MatchString(value) {
		return "", ErrUnresolvedMask
	}
	return value, nil // changed by the user
}

// checkNoMaskLeft is a safety net for masks that ended up in a field that is not visited, e.g.
// because the user copied it there or edited the text around it.
func checkNoMaskLeft(msg proto.Message) error {
	data, err := proto.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if maskPattern.Match(data) {
		return ErrUnresolvedMask
	}
	return nil
}

// MaskReposAndPlans masks the secrets of the given repos and plans in place.
func MaskReposAndPlans(repos []*v1.Repo, plans []*v1.Plan) {
	_ = visitRepoAndPlanSecrets(repos, plans, maskSecret)
}

// RehydrateReposAndPlans returns copies of repos and plans with their masks replaced by the
// secrets found in the stored repos and plans.
func RehydrateReposAndPlans(repos []*v1.Repo, plans []*v1.Plan, storedRepos []*v1.Repo, storedPlans []*v1.Plan) ([]*v1.Repo, []*v1.Plan, error) {
	clone := proto.Clone(&v1.Config{Repos: repos, Plans: plans}).(*v1.Config)

	restore := newSecretRestorer()
	_ = visitRepoAndPlanSecrets(storedRepos, storedPlans, restore.learn)
	if err := visitRepoAndPlanSecrets(clone.Repos, clone.Plans, restore.restore); err != nil {
		return nil, nil, err
	}
	if err := checkNoMaskLeft(clone); err != nil {
		return nil, nil, err
	}
	return clone.Repos, clone.Plans, nil
}

// RehydrateRepo is RehydrateReposAndPlans for requests that carry a single repo.
func RehydrateRepo(repo *v1.Repo, storedRepos []*v1.Repo) (*v1.Repo, error) {
	if repo == nil {
		return nil, errors.New("repo is required")
	}
	repos, _, err := RehydrateReposAndPlans([]*v1.Repo{repo}, nil, storedRepos, nil)
	if err != nil {
		return nil, err
	}
	return repos[0], nil
}

// visitConfigSecrets calls fn for every non-empty secret in the config and stores the result.
// Multihost.Identity and Auth.Users are handled separately in networksanitize.go.
func visitConfigSecrets(c *v1.Config, fn secretFn) error {
	for _, token := range c.GetMultihost().GetPairingTokens() {
		if err := visitString("pairing_token", &token.Secret, fn); err != nil {
			return fmt.Errorf("pairing token %q: %w", token.GetLabel(), err)
		}
	}
	for _, peer := range c.GetMultihost().GetKnownHosts() {
		if err := visitString("initial_pairing_secret", &peer.InitialPairingSecret, fn); err != nil {
			return fmt.Errorf("known host %q: %w", peer.GetInstanceId(), err)
		}
	}
	for _, peer := range c.GetMultihost().GetAuthorizedClients() {
		if err := visitString("initial_pairing_secret", &peer.InitialPairingSecret, fn); err != nil {
			return fmt.Errorf("authorized client %q: %w", peer.GetInstanceId(), err)
		}
	}
	return visitRepoAndPlanSecrets(c.GetRepos(), c.GetPlans(), fn)
}

func visitRepoAndPlanSecrets(repos []*v1.Repo, plans []*v1.Plan, fn secretFn) error {
	for _, repo := range repos {
		if err := visitRepoSecrets(repo, fn); err != nil {
			return fmt.Errorf("repo %q: %w", repo.GetId(), err)
		}
	}
	for _, plan := range plans {
		if err := visitFlags(plan.GetBackupFlags(), fn); err != nil {
			return fmt.Errorf("plan %q: %w", plan.GetId(), err)
		}
		if err := visitHooks(plan.GetHooks(), fn); err != nil {
			return fmt.Errorf("plan %q: %w", plan.GetId(), err)
		}
	}
	return nil
}

func visitRepoSecrets(repo *v1.Repo, fn secretFn) error {
	if repo == nil {
		return nil
	}
	if err := visitString("password", &repo.Password, fn); err != nil {
		return fmt.Errorf("password: %w", err)
	}
	if err := visitURL("uri", &repo.Uri, fn); err != nil {
		return fmt.Errorf("uri: %w", err)
	}
	// Mask all values, not only those with a known sensitive name: env vars hold cloud keys and
	// passwords for arbitrary backends. The names stay readable, the UI validates them.
	for i, env := range repo.Env {
		name, value, _ := strings.Cut(env, "=")
		if value == "" {
			continue
		}
		if err := visitString("env", &value, fn); err != nil {
			return fmt.Errorf("env %q: %w", name, err)
		}
		repo.Env[i] = name + "=" + value
	}
	if err := visitFlags(repo.Flags, fn); err != nil {
		return err
	}
	return visitHooks(repo.Hooks, fn)
}

// commandFlagPattern matches the restic flags whose value is a command line. Such commands can
// embed credentials, e.g. sshpass. Other flags are needed by the UI (sftp.args) or harmless.
var commandFlagPattern = regexp.MustCompile(`(?s)^(\s*(?:--password-command|--stdin-from-command|(?:--option|-o)[\s=]*["']?sftp\.command)[\s=]+)(.+)$`)

func visitFlags(flags []string, fn secretFn) error {
	for i, flag := range flags {
		m := commandFlagPattern.FindStringSubmatch(flag)
		if m == nil {
			continue
		}
		if err := visitString("flag", &m[2], fn); err != nil {
			return fmt.Errorf("flag %q: %w", strings.TrimSpace(m[1]), err)
		}
		flags[i] = m[1] + m[2]
	}
	return nil
}

func visitHooks(hooks []*v1.Hook, fn secretFn) error {
	for i, hook := range hooks {
		var err error
		switch action := hook.GetAction().(type) {
		case *v1.Hook_ActionCommand:
			if action.ActionCommand != nil {
				err = visitString("command", &action.ActionCommand.Command, fn)
			}
		case *v1.Hook_ActionWebhook:
			if action.ActionWebhook != nil {
				err = visitString("webhook", &action.ActionWebhook.WebhookUrl, fn)
			}
		case *v1.Hook_ActionDiscord:
			if action.ActionDiscord != nil {
				err = visitString("discord", &action.ActionDiscord.WebhookUrl, fn)
			}
		case *v1.Hook_ActionGotify:
			if action.ActionGotify != nil {
				if err = visitURL("gotify", &action.ActionGotify.BaseUrl, fn); err == nil {
					err = visitString("gotify", &action.ActionGotify.Token, fn)
				}
			}
		case *v1.Hook_ActionSlack:
			if action.ActionSlack != nil {
				err = visitString("slack", &action.ActionSlack.WebhookUrl, fn)
			}
		case *v1.Hook_ActionShoutrrr:
			if action.ActionShoutrrr != nil {
				err = visitString("shoutrrr", &action.ActionShoutrrr.ShoutrrrUrl, fn)
			}
		case *v1.Hook_ActionHealthchecks:
			if action.ActionHealthchecks != nil {
				err = visitString("healthchecks", &action.ActionHealthchecks.WebhookUrl, fn)
			}
		case *v1.Hook_ActionTelegram:
			if action.ActionTelegram != nil {
				err = visitString("telegram", &action.ActionTelegram.BotToken, fn)
			}
		}
		if err != nil {
			return fmt.Errorf("hook[%d]: %w", i, err)
		}
	}
	return nil
}

// urlPasswordPattern captures the password in scheme://user:password@host. Operating on the string
// instead of net/url keeps the rest of the URI (rest:, s3:, sftp: prefixes, $VARS) byte-identical.
var urlPasswordPattern = regexp.MustCompile(`(?s)^(.*?://[^/:@]*:)([^/]+)(@[^/@]*)(.*)$`)

func visitURL(kind string, uri *string, fn secretFn) error {
	m := urlPasswordPattern.FindStringSubmatch(*uri)
	if m == nil {
		return nil
	}
	// Tie the password to its user and host: after changing the host it has to be entered again.
	if err := visitString(kind+":"+m[1]+m[3], &m[2], fn); err != nil {
		return err
	}
	*uri = m[1] + m[2] + m[3] + m[4]
	return nil
}

func visitString(kind string, value *string, fn secretFn) error {
	if *value == "" {
		return nil
	}
	replacement, err := fn(kind, *value)
	if err != nil {
		return err
	}
	*value = replacement
	return nil
}
