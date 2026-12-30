/*
 * Copyright (c) 2019 Zenichi Amano
 *
 * This file is part of go-push-receiver, which is MIT licensed.
 * See http://opensource.org/licenses/MIT
 */

package pushreceiver

import (
	"fmt"
	"net/http"
	"strings"
)

// RegistrationError is Google's refusal to give a new receiver a token.
type RegistrationError struct {
	StatusCode int
	// Reason is Google's text, such as "PHONE_REGISTRATION_ERROR". It can be empty.
	Reason string
}

func (e *RegistrationError) Error() string {
	reason := e.Reason
	if reason == "" {
		reason = "no token and no reason"
	}

	return fmt.Sprintf("GCM refused the registration with HTTP %d: %s", e.StatusCode, reason)
}

func (e *RegistrationError) temporary() bool {
	return e.StatusCode >= http.StatusInternalServerError || e.StatusCode == http.StatusTooManyRequests ||
		strings.HasPrefix(e.Reason, "PHONE_REGISTRATION_ERROR") || strings.HasPrefix(e.Reason, "SERVICE_NOT_AVAILABLE")
}

type terminalError string

func (e terminalError) Error() string {
	return string(e)
}

type contextualError struct {
	operation string
	cause     error
}

func (e contextualError) Error() string {
	return e.operation + ": " + e.cause.Error()
}

func (e contextualError) Unwrap() error {
	return e.cause
}

func wrapError(cause error, operation string) error {
	if cause == nil {
		return nil
	}

	return contextualError{operation: operation, cause: cause}
}

// ErrGcmAuthorization is authorization error of GCM.
var ErrGcmAuthorization error = terminalError("GCM authorization error")

// ErrLoginRejected is a refused login on the message connection.
var ErrLoginRejected error = terminalError("FCM message connection refused the login")

// ErrLoginUnavailable is a login that failed for a temporary reason.
var ErrLoginUnavailable error = terminalError("FCM message connection is unavailable")

// ErrFcmNotEnoughData is error that data is not enough data from FCM.
var ErrFcmNotEnoughData error = terminalError("data Enough from FCM")

// ErrNotFoundInAppData is error that key not found in app data.
var ErrNotFoundInAppData error = terminalError("key not found")
