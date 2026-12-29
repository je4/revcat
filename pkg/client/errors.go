package client

import (
	"fmt"
	"net/http"

	"emperror.dev/errors"
)

// Sentinel errors returned or matched by the RevCat REST client.
var (
	// ErrNotFound matches HTTP 404 Not Found responses.
	ErrNotFound = errors.New("item not found")
	// ErrUnauthorized matches HTTP 401 Unauthorized responses.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrBadRequest matches HTTP 400 Bad Request responses.
	ErrBadRequest = errors.New("bad request")
	// ErrInternalServerError matches HTTP 500 Internal Server Error responses.
	ErrInternalServerError = errors.New("internal server error")
	// ErrEmptySignature is returned when a request is made with an empty signature.
	ErrEmptySignature = errors.New("signature cannot be empty")
	// ErrNilData is returned when UpdateItem is called with nil SourceData.
	ErrNilData = errors.New("data cannot be nil")
)

// HTTPError represents a non-200 HTTP response from the RevCat REST API.
type HTTPError struct {
	StatusCode int
	Status     string
	Message    string
	Body       []byte
}

// Error returns a formatted description of the HTTP error.
func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("http error %d (%s): %s", e.StatusCode, e.Status, e.Message)
	}
	return fmt.Sprintf("http error %d (%s)", e.StatusCode, e.Status)
}

// Is allows matching HTTPError values against sentinel errors such as
// ErrNotFound and ErrUnauthorized via errors.Is.
func (e *HTTPError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrUnauthorized:
		return e.StatusCode == http.StatusUnauthorized
	case ErrBadRequest:
		return e.StatusCode == http.StatusBadRequest
	case ErrInternalServerError:
		return e.StatusCode == http.StatusInternalServerError
	default:
		return false
	}
}
