package event

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/not-empty/junction/platform/apperror"
)

func TestDispatcherDiscardsPermanentErrorsAndRetriesTheOthers(t *testing.T) {
	failure := errors.New("database down")

	cases := []struct {
		name    string
		err     error
		wantErr bool
	}{
		{name: "success", err: nil},
		{name: "permanent app error is discarded", err: apperror.New(apperror.Validation, "bad")},
		{name: "busy is retried", err: apperror.New(apperror.Unavailable, "busy"), wantErr: true},
		{name: "any other error is retried", err: failure, wantErr: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			registry := Registry{}
			registry.Register("topic", func(ctx context.Context, msg Message) error { return c.err })

			err := Dispatcher(registry, time.Second, nil)(context.Background(), Message{Topic: "topic"})

			if (err != nil) != c.wantErr {
				t.Errorf("err = %v, want error %v", err, c.wantErr)
			}
		})
	}
}
