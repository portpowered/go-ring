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
			"settings":{"advanced_motion_zones":{"zone1":{"vertex1":{"x":"left","y":0.25}}}}}`,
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

func TestListDevicesReadsEveryBatteryLevelFormat(t *testing.T) {
	t.Parallel()

	unreadLevel := []string{"devices[].health.battery_level"}

	for _, testCase := range []struct {
		wire    string
		level   *int
		battery bool
		unread  []string
	}{
		{wire: `64`, level: percent(64), battery: true, unread: nil},
		{wire: `63.6`, level: percent(64), battery: true, unread: nil},
		{wire: `"64"`, level: percent(64), battery: true, unread: nil},
		{wire: `4081`, level: percent(4081), battery: false, unread: nil},
		{wire: `3000000000`, level: nil, battery: false, unread: unreadLevel},
		{wire: `"NaN"`, level: nil, battery: false, unread: unreadLevel},
		{wire: `"unknown"`, level: nil, battery: false, unread: unreadLevel},
		{wire: `{"value":64}`, level: nil, battery: false, unread: unreadLevel},
		{wire: `null`, level: nil, battery: false, unread: nil},
	} {
		t.Run(testCase.wire, func(t *testing.T) {
			t.Parallel()

			response, err := clientAnswering(t, `{"devices":[{"id":42,"kind":"synthetic","description":"Yard","health":{`+
				`"battery_level":`+testCase.wire+`}}]}`).ListDevices(newTestContext(), unreadFieldsRequest())
			require.NoError(t, err)
			require.Equal(t, testCase.unread, response.UnreadFields)
			require.Len(t, response.Devices, 1)
			require.Equal(t, testCase.level, response.Devices[0].Health.BatteryLevel)
			require.Equal(t, testCase.battery, response.Devices[0].Supports(ringapimodels.DeviceCapabilityBattery))
		})
	}
}

func TestListDevicesNamesNoBatteryLevelWithoutHealth(t *testing.T) {
	t.Parallel()

	response, err := clientAnswering(t, `{"devices":[{"id":42,"kind":"synthetic","description":"Yard"}]}`).
		ListDevices(newTestContext(), unreadFieldsRequest())
	require.NoError(t, err)
	require.Empty(t, response.UnreadFields)
	require.Len(t, response.Devices, 1)
	require.False(t, response.Devices[0].Supports(ringapimodels.DeviceCapabilityBattery))
}

func TestGetDeviceDetailLeavesOutValuesItCannotRead(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name    string
		body    string
		battery *float64
		unread  []string
	}{
		{name: "wire", body: `"alerts":[],"health":{"connected":true,"battery_level":"64","tx_rate":1.5}`,
			battery: fraction(64), unread: []string{"device.alerts", "device.health.tx_rate"}},
		{name: "projection", body: `"health":{"connected":true,"battery_level":"unknown"}`,
			battery: nil, unread: []string{"device.health.battery_level"}},
		{name: "not finite", body: `"alerts":{"connection":"online"},"health":{"battery_level":"NaN","tx_rate":1.5}`,
			battery: nil, unread: []string{"device.health.battery_level", "device.health.tx_rate"}},
		{name: "readable", body: `"health":{"connected":true,"battery_level":63.5}`, battery: fraction(63.5), unread: nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			detail, err := detailClient(t, `{"device":{"id":42,"kind":"hp_cam_v1","description":"Yard",`+testCase.body+`}}`).
				GetDeviceDetail(newTestContext(), detailRequest())
			require.NoError(t, err)
			require.Equal(t, testCase.unread, detail.UnreadFields)
			require.Equal(t, int64(42), detail.Device.ID)

			status := detail.Device.Status()
			require.NotNil(t, status.Connection)
			require.Equal(t, ring.ConnectionOnline, *status.Connection)
			require.Equal(t, testCase.battery, status.BatteryPercent)
		})
	}
}

func TestGetDeviceDetailFailsWhenTheDeviceCannotBeIdentified(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"id":     `{"device":{"id":"x","kind":"chime","description":"Hall"}}`,
		"kind":   `{"device":{"id":42,"kind":7,"description":"Hall"}}`,
		"device": `{"device":"chime"}`,
		"syntax": `{"device":`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := detailClient(t, body).GetDeviceDetail(newTestContext(), detailRequest())
			require.Error(t, err)
			require.True(t, ringapimodels.IsInternalServerError(err))
		})
	}
}

func percent(value int) *int { return &value }

func fraction(value float64) *float64 { return &value }

func detailRequest() ring.GetDeviceDetailRequest {
	return ring.GetDeviceDetailRequest{Auth: unreadFieldsRequest().Auth, DeviceID: "42"}
}

func detailClient(t *testing.T, body string) *ring.Client {
	t.Helper()

	return clientAnsweringAt(t, "/device_info/v3/devices/42", body)
}

func unreadFieldsRequest() ring.ListDevicesRequest {
	return ring.ListDevicesRequest{Auth: ring.AuthContext{AccessToken: "test_token", HardwareID: ""}}
}

func clientAnswering(t *testing.T, body string) *ring.Client {
	t.Helper()

	return clientAnsweringAt(t, "/device_info/v3/devices", body)
}

func clientAnsweringAt(t *testing.T, path, body string) *ring.Client {
	t.Helper()

	recorder := httptest.NewRecorder()
	_, err := recorder.WriteString(body)
	require.NoError(t, err)

	answer := recorder.Result()

	t.Cleanup(func() { _ = answer.Body.Close() })

	client, transport := newTestClientWithMockTransport()

	t.Cleanup(func() { _ = client.Close() })
	transport.SetResponse(http.MethodGet, path, answer)

	return client
}
