package pushreceiver_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/portpowered/go-ring/internal/protocol"
	"github.com/portpowered/go-ring/internal/ringerrors"
	pushreceiver "github.com/portpowered/go-ring/third_party/go-push-receiver"
	checkin "github.com/portpowered/go-ring/third_party/go-push-receiver/pb/checkin"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const refusedForNow = "Error=PHONE_REGISTRATION_ERROR"

// scriptedGoogle accepts every step except the token requests, which get answers in order.
type scriptedGoogle struct {
	status   int
	answers  []string
	requests []string
}

func (g *scriptedGoogle) Do(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, ringerrors.NewBadRequestError("read synthetic request", err)
	}

	status, answer := http.StatusOK, `{"authToken":{"token":"synthetic"},"token":"synthetic-token"}`

	switch request.URL.Path {
	case protocol.FCMCheckinPath:
		//nolint:exhaustruct // Only the identity matters here.
		data, err := proto.Marshal(&checkin.AndroidCheckinResponse{
			StatsOk: proto.Bool(true), AndroidId: proto.Uint64(1), SecurityToken: proto.Uint64(2),
		})
		if err != nil {
			return nil, ringerrors.NewBadRequestError("encode synthetic check-in", err)
		}

		answer = string(data)
	case protocol.FCMRegisterPath:
		status, answer = g.status, g.answers[min(len(g.requests), len(g.answers)-1)]
		g.requests = append(g.requests, string(body))
	}

	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader([]byte(answer)))}, nil
}

func TestRegisterRepeatsARefusalThatCanPass(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		status  int
		answers []string
		calls   int
		reason  string
	}{
		"accepted later":     {http.StatusOK, []string{refusedForNow, refusedForNow, "token=synthetic"}, 3, ""},
		"refused every time": {http.StatusOK, []string{refusedForNow}, 5, "PHONE_REGISTRATION_ERROR"},
		"invalid request": {
			http.StatusBadRequest,
			[]string{"Error=INVALID_PARAMETERS: invalid subtype"}, 1, "HTTP 400: INVALID_PARAMETERS: invalid subtype",
		},
		"service away":      {http.StatusOK, []string{"Error=SERVICE_NOT_AVAILABLE", "token=synthetic"}, 2, ""},
		"server error":      {http.StatusBadGateway, []string{"<html>"}, 5, "HTTP 502: no token and no reason"},
		"too many requests": {http.StatusTooManyRequests, []string{""}, 5, "HTTP 429"},
		"unescaped reason": {
			http.StatusBadRequest,
			[]string{"Error=INVALID 100% bad&token=secret"}, 1, "HTTP 400: INVALID 100% bad",
		},
		"empty answer": {http.StatusOK, []string{""}, 1, "no token and no reason"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			google := &scriptedGoogle{status: test.status, answers: test.answers, requests: nil}
			credentials, err := pushreceiver.New(
				&pushreceiver.Config{ApiKey: "", ProjectID: "", AppID: "", VapidKey: ""},
				pushreceiver.WithHTTPClient(google),
				pushreceiver.WithRegisterRetryDelay(time.Microsecond),
			).Register(t.Context())

			require.Len(t, google.requests, test.calls)

			for _, request := range google.requests {
				require.Equal(t, google.requests[0], request, "a repeat must keep the receiver's identity")
				require.Contains(t, request, "X-subtype=wp%3Areceiver.push.com%23")
			}

			if test.reason == "" {
				require.NoError(t, err)
				require.True(t, strings.HasSuffix(credentials.Endpoint, "/synthetic"))

				return
			}

			var refused *pushreceiver.RegistrationError

			require.ErrorAs(t, err, &refused)
			require.ErrorContains(t, err, test.reason)
			require.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestRegisterStopsWaitingWhenItsCallerLeaves(t *testing.T) {
	t.Parallel()

	ctx, leave := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer leave()

	google := &scriptedGoogle{status: http.StatusOK, answers: []string{refusedForNow}, requests: nil}
	_, err := pushreceiver.New(
		&pushreceiver.Config{ApiKey: "", ProjectID: "", AppID: "", VapidKey: ""},
		pushreceiver.WithHTTPClient(google),
		pushreceiver.WithRegisterRetryDelay(time.Hour),
	).Register(ctx)

	var refused *pushreceiver.RegistrationError

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorAs(t, err, &refused)
	require.Len(t, google.requests, 1)
}
