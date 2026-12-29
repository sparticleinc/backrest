package syncapi

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/gen/go/v1sync/v1syncconnect"
	"github.com/garethgeorge/backrest/internal/config"
	"google.golang.org/protobuf/proto"
)

type BackrestSyncStateHandler struct {
	v1syncconnect.UnimplementedBackrestSyncStateServiceHandler
	mgr *SyncManager
}

var _ v1syncconnect.BackrestSyncStateServiceHandler = &BackrestSyncStateHandler{}

func NewBackrestSyncStateHandler(mgr *SyncManager) *BackrestSyncStateHandler {
	return &BackrestSyncStateHandler{
		mgr: mgr,
	}
}

func (h *BackrestSyncStateHandler) SetRemoteClientConfig(ctx context.Context, req *connect.Request[v1sync.SetRemoteClientConfigRequest]) (*connect.Response[v1sync.SetRemoteClientConfigResponse], error) {
	peerKeyID := req.Msg.GetPeerKeyid()
	if peerKeyID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("peer_keyid is required"))
	}

	handle := h.mgr.GetConnectedPeer(peerKeyID)
	if handle == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("peer %q is not connected", peerKeyID))
	}

	// The UI only sees masked credentials (see sanitizePeerState). Restore them from the config the
	// peer sent us so that the peer never receives, and never stores, a mask.
	var remoteConfig *v1sync.RemoteConfig
	if state := h.mgr.peerStateManager.GetPeerState(peerKeyID); state != nil {
		remoteConfig = state.Config
	}
	repos, plans, err := config.RehydrateReposAndPlans(req.Msg.GetRepos(), req.Msg.GetPlans(), remoteConfig.GetRepos(), remoteConfig.GetPlans())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	handle.SendSetConfig(&v1sync.SyncStreamItem_SyncActionSetConfig{
		Repos:         repos,
		Plans:         plans,
		ReposToDelete: req.Msg.GetReposToDelete(),
		PlansToDelete: req.Msg.GetPlansToDelete(),
	})

	return connect.NewResponse(&v1sync.SetRemoteClientConfigResponse{}), nil
}

func (h *BackrestSyncStateHandler) GetPeerSyncStatesStream(ctx context.Context, req *connect.Request[v1sync.SyncStateStreamRequest], stream *connect.ServerStream[v1sync.PeerState]) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Subscribe to the peer state changes
	onStateChangeChan := h.mgr.peerStateManager.OnStateChanged().Subscribe()

	messagesToSend := make(chan *v1sync.PeerState, 100) // Buffered channel to allow sending items without blocking

	sendAllInList := func(peers []*v1.Multihost_Peer) {
		for _, peerState := range peers {
			state := h.mgr.peerStateManager.GetPeerState(peerState.Keyid)
			if state == nil {
				continue // Skip if the peer state is not found
			}
			messagesToSend <- sanitizePeerState(state)
		}
	}

	sendAll := func(cfg *v1.Config) {
		sendAllInList(cfg.GetMultihost().GetKnownHosts())
		sendAllInList(cfg.GetMultihost().GetAuthorizedClients())
	}

	// Start a goroutine to listen for state changes and send them to the stream
	go func() {
		cfg, err := h.mgr.configMgr.Get()
		if err != nil {
			cancel(err)
			return
		}

		// Send initial states for all known hosts and authorized clients
		sendAll(cfg)

		if !req.Msg.Subscribe {
			cancel(nil)
		}

		defer h.mgr.peerStateManager.OnStateChanged().Unsubscribe(onStateChangeChan)
		for {
			select {
			case <-ctx.Done():
				return // Exit the goroutine if the context is done

			case peerState, ok := <-onStateChangeChan:
				if !ok {
					return // Channel closed, exit the goroutine
				}

				select {
				case messagesToSend <- sanitizePeerState(peerState):
				default:
					// If the channel is full, wait for 100 milliseconds before cancelling
					select {
					case messagesToSend <- sanitizePeerState(peerState):
					case <-time.After(100 * time.Millisecond):
						cancel(nil)
						return
					}
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-messagesToSend:
			if !ok {
				return nil
			}
			if err := stream.Send(item); err != nil {
				return connect.NewError(connect.CodeInternal, err)
			}
		}
	}
}

// sanitizePeerState converts a peer state for display in the UI, masking the credentials in the
// peer's config. peerStateToProto itself must stay lossless as it is also used for persistence.
func sanitizePeerState(state *PeerState) *v1sync.PeerState {
	msg := peerStateToProto(state)
	if msg.RemoteConfig != nil {
		msg.RemoteConfig = proto.Clone(msg.RemoteConfig).(*v1sync.RemoteConfig)
		config.MaskReposAndPlans(msg.RemoteConfig.Repos, msg.RemoteConfig.Plans)
	}
	return msg
}
