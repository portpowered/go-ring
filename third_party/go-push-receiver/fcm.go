/*
 * Copyright (c) 2019 Zenichi Amano
 *
 * This file is part of go-push-receiver, which is MIT licensed.
 * See http://opensource.org/licenses/MIT
 */

package pushreceiver

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/portpowered/go-ring/internal/generatedfcm"
	"github.com/portpowered/go-ring/internal/protocol"
	"google.golang.org/protobuf/proto"

	pb "github.com/portpowered/go-ring/third_party/go-push-receiver/pb/mcs"
)

const (
	fidBytesLength    = 17
	fidHeader         = 0b01110000
	fidRandomBitsMask = 0b00010000

	// connectionWorkers are the heartbeat and the reader of one connection.
	connectionWorkers = 2
)

// FCMCredentials is the credentials returned by FCM.
type FCMCredentials struct {
	AppID         string `json:"appId"`
	AndroidID     uint64 `json:"androidId"`
	Endpoint      string `json:"endpoint"`
	SecurityToken uint64 `json:"securityToken"`
	Token         string `json:"token"`
	PrivateKey    []byte `json:"privateKey"`
	PublicKey     []byte `json:"publicKey"`
	AuthSecret    []byte `json:"authSecret"`
}

// Subscribe to FCM.
func (c *Client) Subscribe(ctx context.Context) {
	defer close(c.Events)

	for ctx.Err() == nil {
		var err error
		if c.creds == nil {
			err = c.register(ctx)
		} else {
			_, err = c.checkIn(ctx, &checkInOption{c.creds.AndroidID, c.creds.SecurityToken})
		}

		if err == nil {
			// reset retry count when connection success
			c.backoff.reset()

			err = c.tryToConnect(ctx)
		}

		if err != nil {
			if c.savedCredentialsOnly && credentialsRejected(err) {
				c.emit(ctx, &CredentialsRejectedEvent{err})

				return
			}

			if errors.Is(err, ErrGcmAuthorization) {
				c.emit(ctx, &UnauthorizedError{err})

				c.creds = nil
			}

			if c.retryDisabled {
				return
			}
			// retry
			sleepDuration := c.backoff.duration()
			c.emit(ctx, &RetryEvent{err, sleepDuration})

			tick := time.After(sleepDuration)
			select {
			case <-tick:
			case <-ctx.Done():
				return
			}
		}
	}
}

func credentialsRejected(err error) bool {
	return errors.Is(err, ErrGcmAuthorization) || errors.Is(err, ErrLoginRejected)
}

// Register returns credentials that Google accepts, without opening the message
// connection. It keeps saved credentials that pass the check-in. The check-in
// can accept credentials that the message connection refuses, so a caller that
// saw CredentialsRejectedEvent must register without them.
func (c *Client) Register(ctx context.Context) (*FCMCredentials, error) {
	if c.creds != nil {
		_, err := c.checkIn(ctx, &checkInOption{c.creds.AndroidID, c.creds.SecurityToken})
		if err == nil {
			return c.creds, nil
		}

		if !errors.Is(err, ErrGcmAuthorization) {
			return nil, err
		}
	}

	err := c.register(ctx)
	if err != nil {
		return nil, err
	}

	return c.creds, nil
}

func (c *Client) register(ctx context.Context) error {
	register, err := c.registerGCM(ctx)
	if err != nil {
		return err
	}

	install, err := c.installFCM(ctx)
	if err != nil {
		return err
	}

	creds, err := c.registerFCM(ctx, register, install)
	if err != nil {
		return err
	}

	c.creds = creds
	c.emit(ctx, &UpdateCredentialsEvent{creds})

	return nil
}

func (c *Client) tryToConnect(ctx context.Context) (returnErr error) {
	childCtx, cancelChild := context.WithCancel(ctx)
	defer cancelChild()

	var conn net.Conn

	var err error

	if c.mcsDialContext != nil {
		conn, err = c.mcsDialContext(ctx, protocol.MCSNetwork, protocol.MCSAddress)
	} else {
		dialer := &tls.Dialer{NetDialer: c.dialer, Config: c.tlsConfig}
		conn, err = dialer.DialContext(ctx, protocol.MCSNetwork, protocol.MCSAddress)
	}

	if err != nil {
		return wrapError(err, "dial failed to FCM")
	}

	mcs := c.newMCS(conn)

	var workers sync.WaitGroup

	// Both workers use the connection's state and send events, so they must end
	// before the next connection starts and before Events closes.
	defer func() {
		cancelChild()

		closeErr := conn.Close()
		if closeErr != nil {
			returnErr = errors.Join(returnErr, wrapError(closeErr, "close MCS connection"))
		}

		workers.Wait()
		mcs.disconnect(ctx, "disconnect")
	}()

	err = mcs.sendLoginPacket(childCtx, c.receivedPersistentID)
	if err != nil {
		return wrapError(err, "send login packet failed")
	}

	// start heartbeat
	workers.Add(connectionWorkers)

	go func() {
		defer workers.Done()
		defer cancelChild()

		c.heartbeat.start(
			childCtx,
			c.logger,
			mcs.heartbeatAck,
			func() error {
				return mcs.sendHeartbeatPingPacket(childCtx)
			},
			func() {
				mcs.disconnect(ctx, "heartbeat")
				cancelChild()
			})
	}()

	readResult := make(chan error, 1)

	go func() {
		defer workers.Done()

		readResult <- c.performRead(childCtx, mcs)
	}()

	select {
	case err := <-readResult:
		return err
	case <-childCtx.Done():
		return wrapError(childCtx.Err(), "MCS read cancelled")
	}
}

func (c *Client) performRead(ctx context.Context, mcs *mcs) error {
	// receive version
	err := mcs.receiveVersion(ctx)
	if err != nil {
		return wrapError(err, "receive version failed")
	}

	for {
		// receive tag
		data, err := mcs.performReadTag(ctx)
		if err != nil {
			return wrapError(err, "receive tag failed")
		}

		if data == nil || data.message == nil {
			return ErrFcmNotEnoughData
		}

		err = c.onDataMessage(ctx, data.message)
		if err != nil {
			return wrapError(err, "process data message failed")
		}
	}
}

func (c *Client) onDataMessage(ctx context.Context, tagData proto.Message) error {
	switch data := tagData.(type) {
	case *pb.LoginResponse:
		if data.GetError() != nil {
			return loginError(data.GetError().GetCode())
		}

		c.receivedPersistentID = nil
		c.emit(ctx, &ConnectedEvent{data.GetServerTimestamp()})
	case *pb.DataMessageStanza:
		event, err := decryptData(data, c.creds)
		if err == nil && !c.emit(ctx, event) {
			// The next login does not report this message, so Google sends it again.
			return wrapError(ctx.Err(), "deliver message event")
		}

		// A message that cannot be read is reported too. Google would repeat it forever.
		c.receivedPersistentID = append(c.receivedPersistentID, data.GetPersistentId())

		return err
	}

	return nil
}

// loginError tells a refused login from one that can work later. The codes are
// those of HTTP.
func loginError(code int32) error {
	operation := fmt.Sprintf("login error code %d", code)
	if code >= http.StatusInternalServerError ||
		code == http.StatusTooManyRequests || code == http.StatusRequestTimeout {
		return wrapError(ErrLoginUnavailable, operation)
	}

	return wrapError(ErrLoginRejected, operation)
}

func (c *Client) installFCM(ctx context.Context) (*generatedfcm.InstallationResponse, error) {
	fid, err := generateFID()
	if err != nil {
		return nil, err
	}

	// refs. https://github.com/firebase/firebase-js-sdk/blob/main/packages/installations/src/util/constants.ts#L22
	generatedBody := generatedfcm.InstallationRequest{
		AppId:       generatedfcm.InstallationRequestAppId(c.appID),
		AuthVersion: generatedfcm.FISV2,
		Fid:         fid,
		SdkVersion:  generatedfcm.W0617,
	}
	params := &generatedfcm.CreateFCMInstallationParams{
		Accept:      generatedfcm.CreateFCMInstallationParamsAcceptApplicationjson,
		ContentType: generatedfcm.CreateFCMInstallationParamsContentTypeApplicationjson,
		XGoogApiKey: generatedfcm.CreateFCMInstallationParamsXGoogApiKey(c.apiKey),
	}

	request, err := generatedfcm.NewCreateFCMInstallationRequest(
		"https://"+protocol.FCMInstallationsHost,
		params,
		generatedBody,
	)
	if err != nil {
		return nil, wrapError(err, "create FCM install request")
	}

	res, err := c.post(ctx, request)
	if err != nil {
		return nil, wrapError(err, "request FCM install")
	}
	defer closeResponse(res)

	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, terminalError("server error: " + res.Status)
	}

	var fcmInstallResponse generatedfcm.InstallationResponse

	err = json.NewDecoder(res.Body).Decode(&fcmInstallResponse)
	if err != nil {
		return nil, wrapError(err, "unmarshal FCM install response")
	}

	return &fcmInstallResponse, nil
}

func (c *Client) registerFCM(
	ctx context.Context,
	registerResponse *gcmRegisterResponse,
	installResponse *generatedfcm.InstallationResponse,
) (*FCMCredentials, error) {
	credentials := new(FCMCredentials)

	err := credentials.appendCryptoInfo()
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf(fcmLegacyEndpoint, registerResponse.token)
	body := generatedfcm.FCMRegistrationRequest{
		Web: generatedfcm.FCMWebRegistration{
			Endpoint: endpoint,
			P256dh:   base64.URLEncoding.EncodeToString(credentials.PublicKey),
			Auth:     base64.URLEncoding.EncodeToString(credentials.AuthSecret),
		},
	}

	params := &generatedfcm.RegisterFCMInstallationParams{
		ContentType:                    generatedfcm.RegisterFCMInstallationParamsContentTypeApplicationjson,
		XGoogApiKey:                    generatedfcm.RegisterFCMInstallationParamsXGoogApiKey(c.apiKey),
		XGoogFirebaseInstallationsAuth: installResponse.AuthToken.Token,
	}

	request, err := generatedfcm.NewRegisterFCMInstallationRequest(
		"https://"+protocol.FCMRegistrationsHost,
		params,
		body,
	)
	if err != nil {
		return nil, wrapError(err, "create FCM register request")
	}

	res, err := c.post(ctx, request)
	if err != nil {
		return nil, wrapError(err, "request FCM register")
	}
	defer closeResponse(res)

	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, terminalError("server error: " + res.Status)
	}

	var fcmRegisterResponse generatedfcm.FCMRegistrationResponse

	err = json.NewDecoder(res.Body).Decode(&fcmRegisterResponse)
	if err != nil {
		return nil, wrapError(err, "unmarshal FCM register response")
	}

	// set responses.
	credentials.AppID = c.appID
	credentials.AndroidID = registerResponse.androidID
	credentials.SecurityToken = registerResponse.securityToken
	credentials.Token = fcmRegisterResponse.Token
	credentials.Endpoint = endpoint

	return credentials, nil
}

func generateFID() (string, error) {
	// refs. https://github.com/firebase/firebase-js-sdk/blob/main/packages/installations/src/helpers/generate-fid.ts
	// A valid FID has exactly 22 base64 characters, which is 132 bits, or 16.5
	// bytes. our implementation generates a 17 byte array instead.
	fid := make([]byte, fidBytesLength)

	_, err := rand.Read(fid)
	if err != nil {
		return "", wrapError(err, "generate FID bytes")
	}

	// Replace the first four random bits with the constant FID header.
	fid[0] = fidHeader | (fid[0] % fidRandomBitsMask)

	return base64.StdEncoding.EncodeToString(fid), nil
}
