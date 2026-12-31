package replay_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/portpowered/go-ring/pkg/ring"
	"github.com/portpowered/go-ring/pkg/ringapimodels"
)

// The bodies are synthetic. Ring has sent values that the schema does not allow, but which ones is
// not recorded.
func TestListDevicesLeavesOutValuesItCannotRead(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name   string
		body   string
		unread []string
	}{
		{name: "scalar", body: `{"id":42,"kind":"hp_cam_v1","description":"Yard","health":{"tx_rate":1.5,"siren_on":false}}`,
			unread: []string{"devices[].health.tx_rate"}},
		{name: "deeply nested", body: `{"id":42,"kind":"hp_cam_v1","description":"Yard","health":{"siren_on":false},
			"settings":{"advanced_motion_zones":{"zone1":{"vertex1":{"x":0.25,"y":1}}}}}`,
			unread: []string{"devices[].settings.advanced_motion_zones.zone1.vertex1.x"}},
		{name: "wrong container", body: `{"id":42,"kind":"hp_cam_v1","description":"Yard","health":{"siren_on":false},
			"alerts":["offline"],"created_at":"yesterday","settings":{"live_view_presets":["a",7]}}`,
			unread: []string{"devices[].alerts", "devices[].created_at", "devices[].settings.live_view_presets[]"}},
		{name: "readable", body: `{"id":42,"kind":"hp_cam_v1","description":"Yard","health":{"siren_on":false}}`,
			unread: nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			response, err := clientAnswering(t, `{"devices":[`+testCase.body+
				`,{"id":43,"kind":"chime","description":"Hall"}]}`).ListDevices(newTestContext(), unreadFieldsRequest())
			require.NoError(t, err)
			require.Equal(t, testCase.unread, response.UnreadFields)
			require.Len(t, response.Devices, 2)
			require.Equal(t, "42", response.Devices[0].ID)
			require.Equal(t, "Yard", response.Devices[0].Name)
			require.True(t, response.Devices[0].Supports(ringapimodels.DeviceCapabilitySiren))
			require.Equal(t, "43", response.Devices[1].ID)
		})
	}
}

func TestListDevicesDoesNotRepeatAccountIdentifiersInUnreadFields(t *testing.T) {
	t.Parallel()

	response, err := clientAnswering(t, `{"devices":[
		{"id":42,"kind":"chime","description":"Hall","undeclared_name":1e999}],
		"device_operation_sets":{"3F2A-private":7,"a3f9c1d2e4b5":7,"janedoe":{"operations":7}}}`).
		ListDevices(newTestContext(), unreadFieldsRequest())
	require.NoError(t, err)
	require.Equal(t, []string{"device_operation_sets.*", "device_operation_sets.*.*", "devices[].*"},
		response.UnreadFields)
	require.Len(t, response.Devices, 1)
}

func TestListDevicesFailsWhenADeviceCannotBeIdentified(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"id":     `{"devices":[{"id":"x","kind":"chime","description":"Hall"},{"id":43,"kind":"chime","description":"Den"}]}`,
		"kind":   `{"devices":[{"id":42,"kind":7,"description":"Hall"}]}`,
		"device": `{"devices":["chime",{"id":43,"kind":"chime","description":"Den"}]}`,
		"list":   `{"devices":"none"}`,
		"body":   `["none"]`,
		"syntax": `{"devices":[`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := clientAnswering(t, body).ListDevices(newTestContext(), unreadFieldsRequest())
			require.Error(t, err)
			require.True(t, ringapimodels.IsInternalServerError(err))
		})
	}
}

func unreadFieldsRequest() ring.ListDevicesRequest {
	return ring.ListDevicesRequest{Auth: ring.AuthContext{AccessToken: "test_token", HardwareID: ""}}
}

func clientAnswering(t *testing.T, body string) *ring.Client {
	t.Helper()

	recorder := httptest.NewRecorder()
	_, err := recorder.WriteString(body)
	require.NoError(t, err)

	answer := recorder.Result()

	t.Cleanup(func() { _ = answer.Body.Close() })

	client, transport := newTestClientWithMockTransport()

	t.Cleanup(func() { _ = client.Close() })
	transport.SetResponse(http.MethodGet, "/device_info/v3/devices", answer)

	return client
}
