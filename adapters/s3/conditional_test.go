package s3store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/nicolasvlachos/nvl-media/media"
)

// AWS documents a retryable conflicting operation separately from a
// precondition failure. Exercise error translation with the SDK fixture.
func TestS3Condition(t *testing.T) {
	for _, code := range []string{"PreconditionFailed", "ConditionalRequestConflict"} {
		t.Run(code, func(t *testing.T) {
			client := &errorClient{putErr: &smithy.GenericAPIError{Code: code}}
			s, err := New(client, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			err = s.Put(context.Background(), "logo", strings.NewReader("sample"), 6, "text/plain")
			if err == nil {
				t.Fatal("provider failure lost")
			}
			var api smithy.APIError
			if !errors.As(err, &api) || api.ErrorCode() != code {
				t.Fatal("provider code lost")
			}
			if errors.Is(err, media.ErrWriteConflict) != (code == "ConditionalRequestConflict") {
				t.Errorf("unexpected retry classification for %s", code)
			}
			if errors.Is(err, media.ErrObjectExists) != (code == "PreconditionFailed") {
				t.Errorf("%s classified as existing object, provider code preserved", code)
			}
		})
	}
}
