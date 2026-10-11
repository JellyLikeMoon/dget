package registry

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const maxRegistryErrorBody = 1 << 20

type RegistryError struct {
	Operation  string
	StatusCode int
	Code       string
	Message    string
	Retryable  bool
	RetryAfter string
	Truncated  bool
}

func (e *RegistryError) Error() string {
	description := e.Message
	if description == "" {
		description = http.StatusText(e.StatusCode)
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: registry returned HTTP %d %s: %s", e.Operation, e.StatusCode, e.Code, description)
	}
	return fmt.Sprintf("%s: registry returned HTTP %d: %s", e.Operation, e.StatusCode, description)
}

func registryResponseError(operation string, response *http.Response) error {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxRegistryErrorBody+1))
	if err != nil {
		return fmt.Errorf("%s: read HTTP %d error response: %w", operation, response.StatusCode, err)
	}
	truncated := len(body) > maxRegistryErrorBody
	if truncated {
		body = body[:maxRegistryErrorBody]
	}

	var payload struct {
		Errors []struct {
			Code    string          `json:"code"`
			Message string          `json:"message"`
			Detail  json.RawMessage `json:"detail"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &payload)

	registryError := &RegistryError{
		Operation:  operation,
		StatusCode: response.StatusCode,
		Retryable:  retryableStatus(response.StatusCode),
		RetryAfter: response.Header.Get("Retry-After"),
		Truncated:  truncated,
	}
	if len(payload.Errors) > 0 {
		registryError.Code = payload.Errors[0].Code
		registryError.Message = payload.Errors[0].Message
	}
	if truncated && registryError.Message == "" {
		registryError.Message = fmt.Sprintf("error body exceeded %d bytes", maxRegistryErrorBody)
	}
	return registryError
}

func retryableStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}
