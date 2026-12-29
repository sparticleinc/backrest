package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	"github.com/garethgeorge/backrest/internal/config"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Runs the save flows of the UI against a real restic repo over HTTP: read the masked config, send it
// back, and check that the real credentials are still stored and that no response contains them.
func TestConfigSecretsRoundTrip(t *testing.T) {
	t.Parallel()
	const password, command, envValue = "s3cret-password", "echo s3cret-command", "s3cret-env"

	mgr := createConfigManager(&v1.Config{Modno: 1, Instance: "test"})
	sut := createSystemUnderTest(t, mgr)

	// Record the raw bytes of every response.
	var bodies bytes.Buffer
	mux := http.NewServeMux()
	mux.Handle(v1connect.NewBackrestHandler(sut.handler))
	server := httptest.NewServer(mux)
	defer server.Close()
	client := v1connect.NewBackrestClient(&http.Client{Transport: recordingTransport{&bodies}}, server.URL, connect.WithProtoJSON(), connect.WithAcceptCompression("gzip", nil, nil))

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	go sut.orch.Run(ctx)

	checkStored := func(step string) {
		t.Helper()
		cfg, err := mgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		r := config.FindRepo(cfg, "local")
		if r == nil || r.Password != password || r.Env[0] != "KEY="+envValue || r.Hooks[0].GetActionCommand().GetCommand() != command {
			t.Fatalf("%s: stored credentials were changed: %v", step, r)
		}
		if strings.Contains(bodies.String(), "s3cret") {
			t.Fatalf("%s: a response contains a secret: %s", step, bodies.String())
		}
	}
	getRepo := func() (*v1.Config, *v1.Repo) {
		t.Helper()
		res, err := client.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatal(err)
		}
		r := config.FindRepo(res.Msg, "local")
		if !strings.HasPrefix(r.GetPassword(), "********") {
			t.Fatalf("password is not masked: %q", r.GetPassword())
		}
		return res.Msg, r
	}

	// Create.
	if _, err := client.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: &v1.Repo{
		Id: "local", Uri: t.TempDir(), Password: password, AutoInitialize: false, Env: []string{"KEY=" + envValue},
		Hooks: []*v1.Hook{{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
			Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: command}},
		}},
	}})); err != nil {
		t.Fatalf("AddRepo() create: %v", err)
	}
	checkStored("create")

	// "Test configuration" button on an existing repo.
	_, repo := getRepo()
	exists, err := client.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{Repo: repo}))
	if err != nil || !exists.Msg.Exists {
		t.Fatalf("CheckRepoExists() = %v, %v", exists, err)
	}
	checkStored("check")

	// Edit repo.
	_, repo = getRepo()
	repo.AutoUnlock = true
	if _, err := client.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: repo})); err != nil {
		t.Fatalf("AddRepo() edit: %v", err)
	}
	checkStored("edit repo")

	// Save an unrelated change (this is how plans and settings are saved).
	cfg, _ := getRepo()
	cfg.Plans = append(cfg.Plans, &v1.Plan{Id: "plan", Repo: "local", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}})
	if _, err := client.SetConfig(ctx, connect.NewRequest(cfg)); err != nil {
		t.Fatalf("SetConfig(): %v", err)
	}
	checkStored("save plan")

	// The restored password must still open the repo, and the hook log must not show the command.
	if _, err := client.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "plan"})); err != nil {
		t.Fatalf("Backup(): %v", err)
	}
	var logs strings.Builder
	for _, op := range getOperations(t, sut.oplog) {
		for _, ref := range []string{op.Logref, op.GetOperationRunHook().GetOutputLogref()} {
			if ref == "" {
				continue
			}
			r, err := sut.logStore.Open(ref)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(r)
			r.Close()
			logs.Write(data)
		}
	}
	if !strings.Contains(logs.String(), "[output] s3cret-command") { // printed by the command itself
		t.Errorf("hook did not run, logs: %s", logs.String())
	}
	if strings.Contains(logs.String(), command) {
		t.Errorf("logs contain the hook command: %s", logs.String())
	}

	// A mask that can not be resolved must be rejected without touching the store.
	before, _ := mgr.Get()
	before = proto.Clone(before).(*v1.Config)
	cfg, repo = getRepo()
	repo.Password = "********0123456789abcdef"
	if _, err := client.SetConfig(ctx, connect.NewRequest(cfg)); err == nil {
		t.Error("SetConfig() accepted an unknown mask")
	}
	if _, err := client.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: repo})); err == nil {
		t.Error("AddRepo() accepted an unknown mask")
	}
	if after, _ := mgr.Get(); !proto.Equal(before, after) {
		t.Error("rejected requests modified the config")
	}

	// Remaining responses that contain a config.
	cfg, _ = getRepo()
	cfg.Plans = nil
	if _, err := client.SetConfig(ctx, connect.NewRequest(cfg)); err != nil {
		t.Fatalf("SetConfig(): %v", err)
	}
	checkStored("remove plan")
	if _, err := client.RemoveRepo(ctx, connect.NewRequest(&types.StringValue{Value: "local"})); err != nil {
		t.Fatalf("RemoveRepo(): %v", err)
	}
	if strings.Contains(bodies.String(), "s3cret") {
		t.Error("a response contains a secret")
	}
}

type recordingTransport struct{ out *bytes.Buffer }

func (r recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	r.out.Write(data)
	res.Body = io.NopCloser(bytes.NewReader(data))
	return res, nil
}
