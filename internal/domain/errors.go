package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ErrorKind categorizes domain failures for stable application/problem+json mapping.
type ErrorKind string

const (
	ErrKindValidation         ErrorKind = "VALIDATION_ERROR"
	ErrKindConflict           ErrorKind = "CONFLICT"
	ErrKindPreconditionFailed ErrorKind = "PRECONDITION_FAILED"
	ErrKindNotFound           ErrorKind = "NOT_FOUND"
	ErrKindBusy               ErrorKind = "SERVICE_BUSY"
	ErrKindUnauthorized       ErrorKind = "UNAUTHORIZED"
	ErrKindForbidden          ErrorKind = "FORBIDDEN"
	ErrKindPayloadTooLarge    ErrorKind = "PAYLOAD_TOO_LARGE"
)

// Error carries a stable machine-readable code and user-safe message (no secrets or raw receipts).
type Error struct {
	Kind    ErrorKind
	Code    string
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s (%s): %s: %v", e.Kind, e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%s): %s", e.Kind, e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

func ValidationError(code, msg string) *Error {
	return &Error{Kind: ErrKindValidation, Code: code, Message: msg}
}

func ConflictError(code, msg string) *Error {
	return &Error{Kind: ErrKindConflict, Code: code, Message: msg}
}

func PreconditionError(code, msg string) *Error {
	return &Error{Kind: ErrKindPreconditionFailed, Code: code, Message: msg}
}

func NotFoundError(code, msg string) *Error {
	return &Error{Kind: ErrKindNotFound, Code: code, Message: msg}
}

func BusyError(code, msg string, err error) *Error {
	return &Error{Kind: ErrKindBusy, Code: code, Message: msg, Err: err}
}

func PayloadTooLargeError(code, msg string) *Error {
	return &Error{Kind: ErrKindPayloadTooLarge, Code: code, Message: msg}
}

func ForbiddenError(code, msg string) *Error {
	return &Error{Kind: ErrKindForbidden, Code: code, Message: msg}
}

func AsDomainError(err error) (*Error, bool) {
	var de *Error
	if errors.As(err, &de) {
		return de, true
	}
	return nil, false
}

// SHA256Hex returns lowercase hex SHA-256 of bytes.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SemanticFingerprint computes a canonical SHA-256 fingerprint across booking fields
// so cross-source overlaps (e.g. historical export vs. Flatex PDF) are deterministically detected.
func SemanticFingerprint(accountID, eventType, tradeDate, instrumentKey, qty12, gross4, tradeCcy, netCash4, cashCcy string) string {
	parts := []string{
		strings.TrimSpace(accountID),
		strings.ToUpper(strings.TrimSpace(eventType)),
		strings.TrimSpace(tradeDate),
		strings.ToUpper(strings.TrimSpace(instrumentKey)),
		strings.TrimSpace(qty12),
		strings.TrimSpace(gross4),
		strings.ToUpper(strings.TrimSpace(tradeCcy)),
		strings.TrimSpace(netCash4),
		strings.ToUpper(strings.TrimSpace(cashCcy)),
	}
	return SHA256Hex([]byte(strings.Join(parts, "|")))
}
