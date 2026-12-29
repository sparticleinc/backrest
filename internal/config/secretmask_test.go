package config

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/testing/protocmp"
)

func commandHook(command string) *v1.Hook {
	return &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: command}},
	}
}

// secretConfig returns a config where every secret contains "s3cret".
func secretConfig() *v1.Config {
	return &v1.Config{
		Modno:    3,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "rest",
				Guid:     "guid-rest",
				Uri:      "rest:https://user:s3cret-uri@example.com:8000/path",
				Password: "s3cret-password",
				Env:      []string{"AWS_SECRET_ACCESS_KEY=s3cret-env=with-equals", "EMPTY=", "RESTIC_PASSWORD_FILE=/s3cret-file"},
				Flags: []string{
					"--no-cache",
					"--password-command=/opt/s3cret-flag",
					"--option=sftp.command=sshpass -p s3cret-sshpass ssh host -s sftp",
				},
				Hooks: []*v1.Hook{
					commandHook("bash /onprem/s3cret-a.sh"),
					commandHook("bash /onprem/s3cret-b.sh"),
					{Action: &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com/s3cret-webhook"}}},
					{Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://example.com/s3cret-discord"}}},
					{Action: &v1.Hook_ActionGotify{ActionGotify: &v1.Hook_Gotify{BaseUrl: "https://u:s3cret-base@gotify.example.com", Token: "s3cret-gotify"}}},
					{Action: &v1.Hook_ActionSlack{ActionSlack: &v1.Hook_Slack{WebhookUrl: "https://example.com/s3cret-slack"}}},
					{Action: &v1.Hook_ActionShoutrrr{ActionShoutrrr: &v1.Hook_Shoutrrr{ShoutrrrUrl: "discord://s3cret-shoutrrr@id"}}},
					{Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc.example.com/s3cret-hc"}}},
					{Action: &v1.Hook_ActionTelegram{ActionTelegram: &v1.Hook_Telegram{BotToken: "s3cret-telegram", ChatId: "42"}}},
				},
			},
			{Id: "sftp", Guid: "guid-sftp", Uri: "sftp:user@host:/repo", Password: "s3cret-other", Flags: []string{"--option=sftp.args=-oBatchMode=yes -i /key"}},
		},
		Plans: []*v1.Plan{{
			Id: "plan", Repo: "rest", Paths: []string{"/userdata"},
			BackupFlags: []string{"--stdin-from-command s3cret-plan-flag"},
			Hooks:       []*v1.Hook{commandHook("bash /onprem/s3cret-plan.sh")},
		}},
		Auth: &v1.Auth{Users: []*v1.User{{Name: "admin", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "s3cret-hash"}}}},
		Multihost: &v1.Multihost{
			Identity:          &v1.PrivateKey{Keyid: "keyid", Ed25519Priv: "s3cret-priv", Ed25519Pub: "pub"},
			PairingTokens:     []*v1.Multihost_PairingToken{{Secret: "s3cret-token-1", Label: "same"}, {Secret: "s3cret-token-2", Label: "same"}},
			KnownHosts:        []*v1.Multihost_Peer{{InstanceId: "host", Keyid: "k1", InitialPairingSecret: "s3cret-pairing"}},
			AuthorizedClients: []*v1.Multihost_Peer{{InstanceId: "client", Keyid: "k2", InitialPairingSecret: "s3cret-pairing2"}},
		},
	}
}

func assertProtoEqual(t *testing.T, want, got proto.Message) {
	t.Helper()
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestSanitizeForNetworkMasksAllSecrets(t *testing.T) {
	full := secretConfig()
	sanitized := SanitizeForNetwork(full)

	data, err := protojson.Marshal(sanitized)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "s3cret") {
		t.Errorf("sanitized config still contains secrets: %s", data)
	}
	assertProtoEqual(t, secretConfig(), full) // the stored config must not be modified

	// What the UI needs to render and validate must survive.
	repo := sanitized.Repos[0]
	if !strings.HasPrefix(repo.Uri, "rest:https://user:********") || !strings.HasSuffix(repo.Uri, "@example.com:8000/path") {
		t.Errorf("unexpected uri %q", repo.Uri)
	}
	if !strings.HasPrefix(repo.Env[0], "AWS_SECRET_ACCESS_KEY=********") || repo.Env[1] != "EMPTY=" {
		t.Errorf("unexpected env %q", repo.Env)
	}
	if repo.Flags[0] != "--no-cache" || !strings.HasPrefix(repo.Flags[1], "--password-command=********") {
		t.Errorf("unexpected flags %q", repo.Flags)
	}
	if sftp := sanitized.Repos[1]; sftp.Uri != full.Repos[1].Uri || sftp.Flags[0] != full.Repos[1].Flags[0] {
		t.Errorf("sftp uri and args should be unchanged, got %v", sftp)
	}
	if SanitizeForNetwork(&v1.Config{Repos: []*v1.Repo{{Id: "nopw"}}}).Repos[0].Password != "" {
		t.Error("an unset password must stay empty")
	}
}

func TestRehydrateRestoresAllSecrets(t *testing.T) {
	got, err := RehydrateNetworkSanitizedConfig(SanitizeForNetwork(secretConfig()), secretConfig())
	if err != nil {
		t.Fatal(err)
	}
	assertProtoEqual(t, secretConfig(), got)
}

func TestRehydrateAfterEdits(t *testing.T) {
	tcs := []struct {
		name string
		edit func(c *v1.Config) // applied to both the masked and the expected config
	}{
		{"no-op", func(c *v1.Config) {}},
		{"remove first hook", func(c *v1.Config) { c.Repos[0].Hooks = c.Repos[0].Hooks[1:] }},
		{"swap hooks", func(c *v1.Config) {
			h := c.Repos[0].Hooks
			h[0], h[1] = h[1], h[0]
		}},
		{"remove first of two tokens with the same label", func(c *v1.Config) { c.Multihost.PairingTokens = c.Multihost.PairingTokens[1:] }},
		{"rename env var", func(c *v1.Config) {
			c.Repos[0].Env[0] = "RENAMED" + strings.TrimPrefix(c.Repos[0].Env[0], "AWS_SECRET_ACCESS_KEY")
		}},
		{"remove repo", func(c *v1.Config) { c.Repos = c.Repos[1:] }},
		{"change uri path", func(c *v1.Config) { c.Repos[0].Uri += "/sub" }},
		{"new values win", func(c *v1.Config) {
			c.Repos[0].Password = "new-password"
			c.Repos[0].Uri = "rest:https://user:new@other.example.com/"
			c.Repos[0].Env[0] = "AWS_SECRET_ACCESS_KEY=new"
			c.Repos[0].Hooks[1].GetActionCommand().Command = "new command"
			c.Plans[0].Hooks = append(c.Plans[0].Hooks, commandHook("added"))
		}},
		{"clear password", func(c *v1.Config) { c.Repos[0].Password = "" }},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			edited := SanitizeForNetwork(secretConfig())
			tc.edit(edited)
			want := secretConfig()
			tc.edit(want)

			got, err := RehydrateNetworkSanitizedConfig(edited, secretConfig())
			if err != nil {
				t.Fatal(err)
			}
			assertProtoEqual(t, want, got)
		})
	}
}

// A mask must never be written to the store, whatever the client does with it.
func TestRehydrateRejectsUnresolvableMasks(t *testing.T) {
	unknown := maskPrefix + strings.Repeat("0", maskDigestLen)
	tcs := []struct {
		name string
		edit func(c *v1.Config)
	}{
		{"unknown digest", func(c *v1.Config) { c.Repos[0].Password = unknown }},
		{"bare asterisks", func(c *v1.Config) { c.Repos[0].Password = maskPrefix }},
		{"mask of another field", func(c *v1.Config) { c.Repos[0].Password = strings.SplitN(c.Repos[0].Env[0], "=", 2)[1] }},
		{"text around mask", func(c *v1.Config) { c.Repos[0].Hooks[0].GetActionCommand().Command += " --verbose" }},
		{"mask in unmasked field", func(c *v1.Config) { c.Plans[0].Paths[0] = c.Repos[0].Password }},
		{"uri host changed", func(c *v1.Config) {
			c.Repos[0].Uri = strings.Replace(c.Repos[0].Uri, "example.com", "other.example.com", 1)
		}},
		{"new hook with unknown mask", func(c *v1.Config) { c.Plans[0].Hooks = append(c.Plans[0].Hooks, commandHook(unknown)) }},
		{"renamed user", func(c *v1.Config) { c.Auth.Users[0].Name = "renamed" }},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			edited := SanitizeForNetwork(secretConfig())
			tc.edit(edited)
			got, err := RehydrateNetworkSanitizedConfig(edited, secretConfig())
			if !errors.Is(err, ErrUnresolvedMask) {
				t.Fatalf("expected ErrUnresolvedMask, got err=%v config=%v", err, got)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error leaks a secret: %v", err)
			}
		})
	}
}

// Fails when a string field is added to the config messages without deciding whether it is a secret.
func TestAllStringFieldsAreClassified(t *testing.T) {
	plain := map[string]bool{}
	for _, name := range strings.Fields(`
		Config.instance
		Repo.id Repo.guid Repo.origin_instance_id
		Plan.id Plan.repo Plan.paths Plan.excludes Plan.iexcludes
		Schedule.cron
		Hook.Webhook.template Hook.Discord.template Hook.Slack.template Hook.Shoutrrr.template
		Hook.Healthchecks.template Hook.Gotify.template Hook.Gotify.title_template
		Hook.Telegram.template Hook.Telegram.chat_id
		User.name PrivateKey.keyid
		Multihost.Peer.instance_id Multihost.Peer.keyid Multihost.Peer.instance_url
		Multihost.PairingToken.label Multihost.Permission.scopes`) {
		plain["v1."+name] = true
	}
	masked := map[string]bool{}
	for _, name := range strings.Fields(`
		Repo.uri Repo.password Repo.env Repo.flags Plan.backup_flags
		Hook.Command.command Hook.Webhook.webhook_url Hook.Discord.webhook_url Hook.Slack.webhook_url
		Hook.Shoutrrr.shoutrrr_url Hook.Healthchecks.webhook_url Hook.Gotify.token Hook.Gotify.base_url
		Hook.Telegram.bot_token User.password_bcrypt PrivateKey.ed25519priv PrivateKey.ed25519pub
		Multihost.Peer.initial_pairing_secret Multihost.PairingToken.secret`) {
		masked["v1."+name] = true
	}

	seen := map[protoreflect.FullName]bool{}
	var walk func(md protoreflect.MessageDescriptor)
	walk = func(md protoreflect.MessageDescriptor) {
		if seen[md.FullName()] {
			return
		}
		seen[md.FullName()] = true
		for i := range md.Fields().Len() {
			fd := md.Fields().Get(i)
			switch fd.Kind() {
			case protoreflect.MessageKind:
				walk(fd.Message())
			case protoreflect.StringKind, protoreflect.BytesKind:
				if name := string(fd.FullName()); !plain[name] && !masked[name] {
					t.Errorf("%s is not classified: mask it in visitConfigSecrets or list it as plain here", name)
				}
			}
		}
	}
	walk((&v1.Config{}).ProtoReflect().Descriptor())
	if len(seen) < 10 {
		t.Fatal(fmt.Sprintf("descriptor walk only saw %d messages", len(seen)))
	}
}
