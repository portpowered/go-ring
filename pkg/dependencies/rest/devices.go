package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/portpowered/go-ring/internal/generatedhttp"
	"github.com/portpowered/go-ring/internal/ringerrors"
)

// DeviceInventory is Ring's device list and what this client could not read in it.
type DeviceInventory struct {
	List generatedhttp.DeviceList
	// UnreadFields are the paths of the values that were left out, such as devices[].health.rssi.
	UnreadFields []string
}

// GetDevices retrieves all devices from the Ring API. A value in an unexpected format is left out
// and reported, because it must not hide the account's devices.
func (c *Client) GetDevices(ctx context.Context) (*DeviceInventory, error) {
	req, err := generatedhttp.NewListDevicesRequest(generatedServerBase(c.baseURI))
	if err != nil {
		return nil, ringerrors.NewNetworkError("failed to build list devices request", err)
	}

	var raw json.RawMessage

	err = c.doGeneratedJSON(ctx, req, &raw)
	if err != nil {
		return nil, err
	}

	return decodeDeviceInventory(raw)
}

func decodeDeviceInventory(raw []byte) (*DeviceInventory, error) {
	var list generatedhttp.DeviceList

	err := json.Unmarshal(raw, &list)
	if err == nil {
		return &DeviceInventory{List: list, UnreadFields: nil}, nil
	}

	unread, ok := decodeReadableFields(raw, &list)
	if !ok || slices.ContainsFunc(unread, isIdentityPath) {
		return nil, ringerrors.NewInternalServerError("failed to decode response", err)
	}

	return &DeviceInventory{List: list, UnreadFields: unread}, nil
}

// isIdentityPath reports the values without which a device cannot be addressed or classified.
// Leaving one out would make a device look removed, so the list fails instead.
func isIdentityPath(path string) bool {
	switch path {
	case "devices", "devices[]", "devices[].id", "devices[].kind":
		return true
	default:
		return false
	}
}

// RegisterSession registers the client hardware ID with Ring before API use.
func (c *Client) RegisterSession(ctx context.Context) error {
	body := generatedhttp.ClientSessionRegistration{
		Device: generatedhttp.ClientSessionRegistration_Device{
			HardwareId: c.hardwareIDFor(ctx),
			Metadata: generatedhttp.ClientSessionRegistration_Device_Metadata{
				ApiVersion:           generatedhttp.N11,
				DeviceModel:          deviceModel,
				AdditionalProperties: nil,
			},
			AdditionalProperties: nil,
			Os:                   generatedhttp.ClientSessionRegistrationDeviceOsAndroid,
		},
		AdditionalProperties: nil,
	}

	req, err := generatedhttp.NewRegisterClientSessionRequest(generatedServerBase(c.baseURI), body)
	if err != nil {
		return ringerrors.NewNetworkError("failed to build client session request", err)
	}

	err = c.doGeneratedJSON(ctx, req, nil)
	// Ring answers a throttled registration with 406 Not Acceptable rather than 429.
	if ringerrors.IsHTTPStatusCode(err, http.StatusNotAcceptable) {
		return &ringerrors.RateLimitError{Message: "client session registration throttled", Err: err}
	}

	return err
}

// GetDeviceHealth retrieves health data for a specific device.
func (c *Client) GetDeviceHealth(ctx context.Context, deviceID int64) (*generatedhttp.LegacyDeviceHealth, error) {
	var health generatedhttp.LegacyDeviceHealth

	req, err := generatedhttp.NewGetLegacyDeviceHealthRequest(generatedServerBase(c.baseURI), deviceID)
	if err != nil {
		return nil, ringerrors.NewNetworkError("failed to build device health request", err)
	}

	err = c.doGeneratedJSON(ctx, req, &health)
	if err != nil {
		return nil, err
	}

	return &health, nil
}
