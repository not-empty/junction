package apperror

import "testing"

func TestOnlyUnavailableIsTemporary(t *testing.T) {
	for _, kind := range []Kind{BadRequest, Validation, Unauthorized, Forbidden, NotFound, Conflict, PayloadTooLarge} {
		if New(kind, "x").Temporary() {
			t.Errorf("kind %d is temporary, want permanent", kind)
		}
	}

	if !New(Unavailable, "x").Temporary() {
		t.Error("Unavailable is permanent, want temporary")
	}
}
