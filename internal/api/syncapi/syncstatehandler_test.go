package syncapi

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"google.golang.org/protobuf/proto"
)

func TestRemoteConfigSecretsRoundTrip(t *testing.T) {
	remote := &v1sync.RemoteConfig{Repos: []*v1.Repo{{Id: "repo", Uri: "/repo", Password: "s3cret", Env: []string{"KEY=s3cret-env"}}}}
	stored := proto.Clone(remote).(*v1sync.RemoteConfig)

	psm := NewInMemoryPeerStateManager()
	state := newPeerState("client", "keyid")
	state.Config = remote
	psm.SetPeerState("keyid", state)

	stream := newBidiSyncCommandStream()
	mgr := &SyncManager{
		peerStateManager: psm,
		connectedPeers:   map[string]*connectedPeerHandle{"keyid": {stream: stream}},
	}

	// What the UI receives is masked, and masking must not touch the stored state.
	masked := sanitizePeerState(psm.GetPeerState("keyid")).RemoteConfig
	if repo := masked.Repos[0]; repo.Password == "s3cret" || repo.Env[0] == "KEY=s3cret-env" || repo.Password == "" {
		t.Fatalf("remote config is not masked: %v", repo)
	}
	if !proto.Equal(stored, psm.GetPeerState("keyid").Config) {
		t.Fatal("masking modified the stored peer state")
	}

	// Saving it from the UI pushes the real values to the peer.
	handler := NewBackrestSyncStateHandler(mgr)
	masked.Repos[0].AutoUnlock = true
	if _, err := handler.SetRemoteClientConfig(context.Background(), connect.NewRequest(&v1sync.SetRemoteClientConfigRequest{
		PeerKeyid: "keyid", Repos: masked.Repos,
	})); err != nil {
		t.Fatal(err)
	}
	sent := (<-stream.sendChan).GetSetConfig().GetRepos()[0]
	if sent.Password != "s3cret" || sent.Env[0] != "KEY=s3cret-env" || !sent.AutoUnlock {
		t.Errorf("unexpected repo sent to the peer: %v", sent)
	}

	masked.Repos[0].Password = "********0123456789abcdef"
	if _, err := handler.SetRemoteClientConfig(context.Background(), connect.NewRequest(&v1sync.SetRemoteClientConfigRequest{
		PeerKeyid: "keyid", Repos: masked.Repos,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("expected an invalid argument error, got %v", err)
	}
	if len(stream.sendChan) != 0 {
		t.Error("an unresolvable mask was sent to the peer")
	}
}
