package replay_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/portpowered/go-ring/internal/protocol"
	"github.com/portpowered/go-ring/internal/ringerrors"
	"github.com/portpowered/go-ring/internal/testkit/replay"
	"github.com/portpowered/go-ring/pkg/ring"
	"github.com/portpowered/go-ring/pkg/ringapimodels"
	mcsPB "github.com/portpowered/go-ring/third_party/go-push-receiver/pb/mcs"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const (
	syntheticDHParameter   = "dh=BHzyexiNA09-ilI4AwS1GsPAiWnid_IbNaYLSPxHZpl4B3dVENuO0EApPZrGn3Qw27p9reY86YIpngS3nSJ4c9E"
	syntheticSaltParameter = "salt=Hx8fHx8fHx8fHx8fHx8fHw"
	fcmReplayTimeout       = 5 * time.Second
)

// forbiddenRingTransport fails a test in which push listening contacts Ring.
type forbiddenRingTransport struct{ t *testing.T }

func (transport forbiddenRingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.t.Errorf("push receiver contacted Ring at %s", request.URL.Host)

	return nil, ringerrors.NewNetworkError("unexpected Ring request", net.ErrClosed)
}

func TestListenPushDecryptsHeadersWithExtraParameters(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ name, cryptoKey, encryption string }{
		{"second key parameter", syntheticDHParameter + "=;p256ecdsa=BA__8A", syntheticSaltParameter + "=="},
		{"key parameter first", "p256ecdsa=BA__8A; " + syntheticDHParameter + "=", syntheticSaltParameter + "=="},
		{"separate keys", "p256ecdsa=BA__8A," + syntheticDHParameter, syntheticSaltParameter},
		{"key id and size", "keyid=a;" + syntheticDHParameter, "keyid=a; " + syntheticSaltParameter + "; rs=4096"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			events := listenToSyntheticEvent(t, test.cryptoKey, test.encryption)
			message := waitForFCMRingMessage(t, t.Context(), events)
			require.NoError(t, message.Err)
			require.Equal(t, "123456", message.DeviceID)
			require.Equal(t, ring.PushActionDing, message.Action)
		})
	}
}

func TestListenPushReportsUnusableHeaders(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ name, cryptoKey, encryption string }{
		{"short key", "d", syntheticSaltParameter},
		{"missing key", "p256ecdsa=BA__8A", syntheticSaltParameter},
		{"missing salt", syntheticDHParameter, "rs=4096"},
		{"invalid salt", syntheticDHParameter, "salt=!"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			events := listenToSyntheticEvent(t, test.cryptoKey, test.encryption)

			for event := range events {
				require.NotEqual(t, ring.PushMessage, event.Kind)

				if event.Kind == ring.PushRetry {
					require.Error(t, event.Err)

					return
				}
			}

			t.Fatal("receiver ended without reporting the unusable message")
		})
	}
}

func TestListenPushStopsWhenCredentialsAreRejected(t *testing.T) {
	t.Parallel()

	var requests int

	client := newOfflineRingClient(t, replayRoundTripper(func(request *http.Request) (*http.Response, error) {
		requests++

		return fcmStatusResponse(request, http.StatusUnauthorized), nil
	}), nil)

	connection, err := client.ListenPush(t.Context(), ring.ListenPushRequest{
		Credentials: loadFCMRingEventTranscript(t).Credentials,
	})
	require.NoError(t, err)

	kinds := make([]ring.FCMEventKind, 0, 1)

	for event := range connection.Events() {
		kinds = append(kinds, event.Kind)
		require.Error(t, event.Err)
	}

	require.Equal(t, []ring.FCMEventKind{ring.PushRejected}, kinds)
	require.Equal(t, 1, requests, "a rejected listener must not register a new receiver")
}

// Google's check-in still accepts credentials whose login it refuses.
func TestRejectedListenerRecoversWithEmptyCredentials(t *testing.T) {
	t.Parallel()

	var last ring.FCMEvent

	for event := range listenToMCSPeer(t, serveFCMLoginError(t, http.StatusUnauthorized)) {
		require.NotEqual(t, ring.PushConnected, event.Kind)

		last = event
	}

	require.Equal(t, ring.PushRejected, last.Kind)
	require.ErrorContains(t, last.Err, "401")

	rejected := loadFCMRingEventTranscript(t).Credentials
	transport := replay.NewTransport(
		slices.Concat(loadFCMExchanges(t, "checkin-existing"), loadFCMExchanges(t, fcmRegistrationFixtures()...))...,
	)
	client := newOfflineRingClient(t, fcmReplayNormalizer{next: transport}, nil)

	same, err := client.RegisterPushReceiver(t.Context(), ring.RegisterPushReceiverRequest{Credentials: rejected})
	require.NoError(t, err)
	require.NotContains(t, string(same.Credentials), "legacy-registration-token")

	replaced, err := client.RegisterPushReceiver(t.Context(), ring.RegisterPushReceiverRequest{Credentials: nil})
	require.NoError(t, err)
	require.Contains(t, string(replaced.Credentials), "legacy-registration-token")
	require.NoError(t, transport.AssertConsumed())
}

func TestListenPushRetriesATemporaryLoginError(t *testing.T) {
	t.Parallel()

	for _, code := range []int32{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(int(code)), func(t *testing.T) {
			t.Parallel()

			for event := range listenToMCSPeer(t, serveFCMLoginError(t, code)) {
				require.NotEqual(t, ring.PushRejected, event.Kind)

				if event.Kind == ring.PushRetry {
					require.Error(t, event.Err)

					return
				}
			}

			t.Fatal("listener ended after a temporary login error")
		})
	}
}

func serveFCMLoginError(t *testing.T, code int32) func(context.Context, *tls.Conn) {
	t.Helper()

	return func(_ context.Context, peer *tls.Conn) {
		defer func() { _ = peer.Close() }()

		version, _, _, err := readReplayMCSFrame(peer, true)
		if err != nil {
			t.Errorf("read login: %v", err)

			return
		}

		//nolint:exhaustruct // The refused login carries only the required fields and the error.
		response, err := proto.Marshal(&mcsPB.LoginResponse{
			Id:    proto.String("synthetic-login"),
			Error: &mcsPB.ErrorInfo{Code: proto.Int32(code)},
		})
		if err != nil {
			t.Errorf("encode login response: %v", err)

			return
		}

		err = writeReplayMCSFrame(peer, version, loadFCMReplayLoginTranscript(t).Server.Tag, response)
		if err != nil {
			t.Errorf("write login response: %v", err)
		}
	}
}

func TestListenPushReleasesTheSourceAfterRejection(t *testing.T) {
	t.Parallel()

	released := make(chan struct{})
	client, err := ring.NewClient(ring.WithFCMSource(
		func(ctx context.Context, _ json.RawMessage) (<-chan ring.FCMEvent, error) {
			events := make(chan ring.FCMEvent, 1)
			//nolint:exhaustruct // Only the kind matters here.
			events <- ring.FCMEvent{Kind: ring.PushRejected}

			context.AfterFunc(ctx, func() { close(released) })

			return events, nil
		}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	_, err = client.ListenPush(t.Context(), ring.ListenPushRequest{Credentials: json.RawMessage(`{}`)})
	require.NoError(t, err)

	select {
	case <-released:
	case <-time.After(fcmReplayTimeout):
		t.Fatal("the source kept running after the connection ended")
	}
}

func TestRegisterPushReceiverReportsMalformedCredentialsAsABadRequest(t *testing.T) {
	t.Parallel()

	client := newOfflineRingClient(t, forbiddenRingTransport{t: t}, nil)

	for _, credentials := range []string{`{`, `{}`} {
		_, err := client.RegisterPushReceiver(t.Context(), ring.RegisterPushReceiverRequest{
			Credentials: json.RawMessage(credentials),
		})
		require.True(t, ringapimodels.IsBadRequestError(err), err)
		require.False(t, ringapimodels.IsConnectionError(err), err)
	}
}

func TestListenPushRequiresCredentials(t *testing.T) {
	t.Parallel()

	client := newOfflineRingClient(t, forbiddenRingTransport{t: t}, nil)

	_, err := client.ListenPush(t.Context(), ring.ListenPushRequest{Credentials: nil})
	require.Error(t, err)

	_, err = client.ListenPush(t.Context(), ring.ListenPushRequest{Credentials: json.RawMessage(`{}`)})
	require.Error(t, err)
}

func TestRegisterPushReceiverRegistersWithoutOpeningTheConnection(t *testing.T) {
	t.Parallel()

	transport := replay.NewTransport(loadFCMExchanges(t, fcmRegistrationFixtures()...)...)
	client := newOfflineRingClient(t, fcmReplayNormalizer{next: transport}, nil)

	receiver, err := client.RegisterPushReceiver(t.Context(), ring.RegisterPushReceiverRequest{Credentials: nil})
	require.NoError(t, err)
	require.NotEmpty(t, receiver.Token)
	require.NoError(t, transport.AssertConsumed())

	var credentials struct {
		Token string `json:"token"`
	}

	require.NoError(t, json.Unmarshal(receiver.Credentials, &credentials))
	require.Equal(t, receiver.Token, credentials.Token)
}

func TestRegisterPushReceiverKeepsAcceptedCredentials(t *testing.T) {
	t.Parallel()

	transport := replay.NewTransport(loadFCMExchanges(t, "checkin-existing")...)
	client := newOfflineRingClient(t, transport, nil)

	receiver, err := client.RegisterPushReceiver(t.Context(), ring.RegisterPushReceiverRequest{
		Credentials: loadFCMRingEventTranscript(t).Credentials,
	})
	require.NoError(t, err)
	require.Equal(t, "synthetic-fcm-token", receiver.Token)
	require.NoError(t, transport.AssertConsumed())
}

func TestRegisterPushReceiverReplacesOnlyRejectedCredentials(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name    string
		status  int
		replace bool
	}{
		{"rejected", http.StatusUnauthorized, true},
		{"unavailable", http.StatusServiceUnavailable, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			registration := fcmReplayNormalizer{
				next: replay.NewTransport(loadFCMExchanges(t, fcmRegistrationFixtures()...)...),
			}

			checked := false
			client := newOfflineRingClient(t, replayRoundTripper(func(request *http.Request) (*http.Response, error) {
				if !checked {
					checked = true

					return fcmStatusResponse(request, test.status), nil
				}

				return registration.RoundTrip(request)
			}), nil)

			receiver, err := client.RegisterPushReceiver(t.Context(), ring.RegisterPushReceiverRequest{
				Credentials: loadFCMRingEventTranscript(t).Credentials,
			})
			if !test.replace {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			require.Contains(t, string(receiver.Credentials), "legacy-registration-token")
		})
	}
}

// listenToSyntheticEvent serves one encrypted event with the given headers.
func listenToSyntheticEvent(t *testing.T, cryptoKey, encryption string) <-chan ring.FCMEvent {
	t.Helper()

	transcript := loadFCMRingEventTranscript(t)
	payload := string(transcript.ServerMessage.Payload)
	payload = strings.Replace(payload, syntheticDHParameter+"=", cryptoKey, 1)
	payload = strings.Replace(payload, syntheticSaltParameter+"==", encryption, 1)

	require.Contains(t, payload, `"`+cryptoKey+`"`)
	require.Contains(t, payload, `"`+encryption+`"`)

	transcript.ServerMessage.Payload = json.RawMessage(payload)
	login := loadFCMReplayLoginTranscript(t)

	return listenToMCSPeer(t, func(ctx context.Context, peer *tls.Conn) {
		serveFCMRingEventTranscript(ctx, peer, login, transcript, make(chan error, 1))
	})
}

// listenToMCSPeer connects ListenPush to one loopback MCS connection.
func listenToMCSPeer(t *testing.T, serve func(context.Context, *tls.Conn)) <-chan ring.FCMEvent {
	t.Helper()

	certificate, roots := replayMCSTLSCertificate(t)
	//nolint:exhaustruct // Unspecified TLS options intentionally use the safe library defaults.
	serverConfig := &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13}
	//nolint:exhaustruct // Unspecified TLS options intentionally use the safe library defaults.
	clientConfig := &tls.Config{RootCAs: roots, ServerName: protocol.MCSHost, MinVersion: tls.VersionTLS13}

	ctx, cancel := context.WithTimeout(t.Context(), fcmReplayTimeout)
	t.Cleanup(cancel)

	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		peer, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}

		serve(ctx, tls.Server(peer, serverConfig))
	}()

	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		dialer := &tls.Dialer{NetDialer: nil, Config: clientConfig}

		connection, dialErr := dialer.DialContext(ctx, "tcp", listener.Addr().String())
		if dialErr != nil {
			return nil, ringerrors.NewNetworkError("dial synthetic MCS peer", dialErr)
		}

		return connection, nil
	}

	client := newOfflineRingClient(t, replay.NewTransport(loadFCMExchanges(t, "checkin-existing")...), dial)
	connection, err := client.ListenPush(ctx, ring.ListenPushRequest{
		Credentials: loadFCMRingEventTranscript(t).Credentials,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })

	return connection.Events()
}

func newOfflineRingClient(t *testing.T, fcm http.RoundTripper, dial ring.FCMDialContext) *ring.Client {
	t.Helper()

	if dial == nil {
		dial = func(context.Context, string, string) (net.Conn, error) {
			t.Error("unexpected FCM message connection")

			return nil, ringerrors.NewNetworkError("unexpected FCM message connection", net.ErrClosed)
		}
	}

	client, err := ring.NewClient(
		ring.WithHTTPClient(&http.Client{Transport: forbiddenRingTransport{t: t}}),
		ring.WithFCMHTTPTransport(fcm),
		ring.WithFCMDialContext(dial),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	return client
}

func fcmRegistrationFixtures() []string {
	return []string{"checkin", "legacy-registration", "installation", "registration"}
}

func loadFCMExchanges(t *testing.T, names ...string) []replay.Exchange {
	t.Helper()

	exchanges := make([]replay.Exchange, 0, len(names))

	for _, name := range names {
		exchange, err := replay.LoadExchange(filepath.Join("fixtures", "http", "synthetic", "fcm", name+".json"))
		require.NoError(t, err)

		exchanges = append(exchanges, exchange)
	}

	return exchanges
}

func fcmStatusResponse(request *http.Request, status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    request,
	}
}
