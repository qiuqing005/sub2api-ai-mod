package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type drainPluginClient struct {
	pluginv1.TransportPluginClient
	stream *drainPluginStream
}

func (p *drainPluginClient) Forward(ctx context.Context, _ ...grpc.CallOption) (pluginv1.TransportPlugin_ForwardClient, error) {
	p.stream.ctx = ctx
	return p.stream, nil
}

type drainPluginStream struct {
	pluginv1.TransportPlugin_ForwardClient
	ctx     context.Context
	headers bool
}

func (s *drainPluginStream) Context() context.Context            { return s.ctx }
func (s *drainPluginStream) Send(*pluginv1.ForwardRequest) error { return nil }
func (s *drainPluginStream) CloseSend() error                    { return nil }
func (s *drainPluginStream) Recv() (*pluginv1.ForwardResponse, error) {
	if s.headers {
		s.headers = false
		return &pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Start{
			Start: &pluginv1.ForwardResponseStart{StatusCode: http.StatusOK},
		}}, nil
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func TestPluginNonStreamDrain(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		headers, closeEarly, reject, alreadyGone bool
	}{
		{name: "waiting_for_headers"},
		{name: "waiting_for_body", headers: true},
		{name: "response_closed", headers: true, closeEarly: true},
		{name: "limit", reject: true},
		{name: "no_new_attempt", alreadyGone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, cancel := context.WithCancel(context.Background())
				ctx, drain := WithNonStreamDisconnectDrain(client, time.Minute)
				defer drain.Stop()
				if tc.reject {
					other, leave := context.WithCancel(context.Background())
					_, held := WithNonStreamDisconnectDrain(other, time.Minute)
					defer held.Stop()
					leave()
					require.True(t, held.Begin())
					drain.SetRuntimeLimit(func() int { return 1 })
				}
				want := NonStreamDrainStats()
				ctx, release := detachUpstreamContext(ctx)
				defer release()
				stream := &drainPluginStream{headers: tc.headers}
				runtime := &pluginRuntime{api: &drainPluginClient{stream: stream}}
				require.True(t, runtime.beginRequest())
				request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
				if tc.alreadyGone {
					cancel()
				}
				var resp *http.Response
				var err error
				go func() {
					resp, err = runtime.roundTrip(ctx, request, "", &Account{ID: 1})
					if err != nil {
						runtime.finishRequest()
					}
				}()
				synctest.Wait()
				if tc.alreadyGone {
					require.Nil(t, stream.ctx)
					require.ErrorIs(t, err, context.Canceled)
					require.Zero(t, runtime.inFlight.Load())
					require.Equal(t, want, NonStreamDrainStats())
					return
				}
				require.NotNil(t, stream.ctx)
				require.NoError(t, err)
				require.Equal(t, tc.headers, resp != nil)
				cancel()
				synctest.Wait()
				switch {
				case tc.reject:
					want.Rejected++
				case tc.closeEarly:
					require.Equal(t, want.Active+1, NonStreamDrainStats().Active)
					require.NoError(t, resp.Body.Close())
					require.True(t, drain.MarkBilling())
					want.Completed++
				default:
					require.Equal(t, want.Active+1, NonStreamDrainStats().Active)
					time.Sleep(time.Minute)
					synctest.Wait()
					want.TimedOut++
				}
				require.ErrorIs(t, stream.ctx.Err(), context.Canceled)
				if tc.headers {
					if !tc.closeEarly {
						_, err = io.ReadAll(resp.Body)
						require.ErrorIs(t, err, context.Canceled)
					}
					require.NoError(t, resp.Body.Close())
				} else {
					var transportErr *PluginTransportError
					require.ErrorAs(t, err, &transportErr)
					require.True(t, transportErr.RequestSent)
				}
				require.Zero(t, runtime.inFlight.Load())
				require.Equal(t, want, NonStreamDrainStats())
			})
		})
	}
}
