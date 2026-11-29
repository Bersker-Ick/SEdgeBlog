package apierr

import "testing"

func TestErrorAccessors(t *testing.T) {
	err := New(409, "CONFLICT", "resource changed")
	err.Details = map[string]string{"field": "revision"}
	if err.HTTPStatus() != 409 {
		t.Fatalf("HTTPStatus = %d", err.HTTPStatus())
	}
	if err.ErrorCode() != "CONFLICT" {
		t.Fatalf("ErrorCode = %q", err.ErrorCode())
	}
	if err.Error() != "resource changed" {
		t.Fatalf("Error() = %q", err.Error())
	}
	details, ok := err.ErrorDetails().(map[string]string)
	if !ok || details["field"] != "revision" {
		t.Fatalf("ErrorDetails = %#v", err.ErrorDetails())
	}
}
