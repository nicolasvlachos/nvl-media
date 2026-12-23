package s3store

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type bucketProbe struct {
	*fakeClient
	result *s3.HeadBucketOutput
	err    error
}

func (b bucketProbe) HeadBucket(ctx context.Context, in *s3.HeadBucketInput, _ ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	if in.Bucket == nil || *in.Bucket != "media" {
		panic("wrong bucket")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.result, b.err
}

func TestBucketReadiness(t *testing.T) {
	ok := &s3.HeadBucketOutput{}
	for _, tc := range []struct {
		name   string
		client Client
		want   bool
	}{
		{"ready", bucketProbe{&fakeClient{}, ok, nil}, true},
		{"empty", bucketProbe{&fakeClient{}, nil, nil}, false},
		{"denied", bucketProbe{&fakeClient{}, ok, errors.New("private detail")}, false},
		{"unsupported", &fakeClient{}, false},
		{"cancelled", bucketProbe{&fakeClient{}, ok, nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := New(tc.client, "media")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.name == "cancelled" {
				cancel()
			}
			err = st.Check(ctx)
			if (err == nil) != tc.want || err != nil && err.Error() == "private detail" {
				t.Fatal(err)
			}
		})
	}
}
