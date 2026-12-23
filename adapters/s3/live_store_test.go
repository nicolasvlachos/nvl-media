package s3store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/nicolasvlachos/nvl-media/media"
)

func TestLiveStore(t *testing.T) {
	port := os.Getenv("NVL_TEST_RUSTFS_PORT")
	if port == "" {
		t.Skip("requires disposable loopback RustFS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		t.Fatal(err)
	}
	endpoint := "http://127.0.0.1:" + port
	client := s3.New(s3.Options{BaseEndpoint: &endpoint, UsePathStyle: true, Region: "us-east-1", ResponseChecksumValidation: aws.ResponseChecksumValidationWhenSupported,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "mediafixture", SecretAccessKey: os.Getenv("NVL_TEST_RUSTFS_KEY")}, nil
		})})
	bucket := fmt.Sprintf("nvl-test-%d", time.Now().UnixNano())
	_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &bucket})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: &bucket}); err != nil {
			t.Error(err)
		}
	}()
	st, err := New(client, bucket)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("readiness", func(t *testing.T) {
		if err := st.Check(ctx); err != nil {
			t.Fatal(err)
		}
	})
	get := func(key string) ([]byte, error) {
		r, err := st.Open(ctx, key)
		if err != nil {
			return nil, err
		}
		data, e := io.ReadAll(r)
		return data, errors.Join(e, r.Close())
	}
	for _, n := range []int{0, 1, 511, 512, 32768, 32769, 1 << 20, 5 << 20, 16 << 20} {
		t.Run(fmt.Sprint("round-trip-", n), func(t *testing.T) {
			key := fmt.Sprintf("folder/test-%d.bin", n)
			body := bytes.Repeat([]byte{77}, n)
			if e := st.Put(ctx, key, bytes.NewReader(body), int64(n), "application/octet-stream"); e != nil {
				t.Fatal(e)
			}
			defer st.Delete(ctx, key)
			if got, e := get(key); e != nil || !bytes.Equal(got, body) {
				t.Fatal(len(got), e)
			}
			if e := st.Put(ctx, key, strings.NewReader("second"), 6, "text/plain"); !errors.Is(e, media.ErrObjectExists) {
				t.Fatal("exclusive create", e)
			}
			if got, e := get(key); e != nil || !bytes.Equal(got, body) {
				t.Fatal("collision replaced bytes", e)
			}
			if e := st.Delete(ctx, key); e != nil {
				t.Fatal(e)
			}
			if _, e := get(key); !errors.Is(e, media.ErrNotFound) {
				t.Fatal("expected missing", e)
			}
			if e := st.Delete(ctx, key); e != nil {
				t.Fatal("repeated delete", e)
			}
		})
	}
	t.Run("contested-key", func(t *testing.T) {
		var wg sync.WaitGroup
		results := make([]error, 24)
		gate := make(chan struct{})
		for i := range results {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				results[i] = st.Put(ctx, "race", bytes.NewReader([]byte{byte(i)}), 1, "application/octet-stream")
			}()
		}
		close(gate)
		wg.Wait()
		defer st.Delete(ctx, "race")
		win := 0
		for i, e := range results {
			if e == nil {
				win++
				got, e := get("race")
				if e != nil || !bytes.Equal(got, []byte{byte(i)}) {
					t.Errorf("different winner %d", i)
				}
			} else if !errors.Is(e, media.ErrObjectExists) && !errors.Is(e, media.ErrWriteConflict) {
				t.Error(e)
			}
		}
		if win != 1 {
			t.Errorf("winners %d", win)
		}
	})
	for _, key := range []string{"simple.pdf", "one/a b+%.pdf", "reports/Αθήνα.pdf"} {
		t.Run("delivery-"+key, func(t *testing.T) {
			if e := st.Put(ctx, key, strings.NewReader("private"), 7, "application/pdf"); e != nil {
				t.Fatal(e)
			}
			defer st.Delete(ctx, key)
			uri, _ := url.Parse(endpoint)
			uri.Path = "/" + bucket + "/" + key
			resp, e := http.Get(uri.String())
			{
				if e != nil {
					t.Fatal(e)
				}
				resp.Body.Close()
				if resp.StatusCode != 403 {
					t.Fatalf("anonymous %d", resp.StatusCode)
				}
			}
			link, e := st.PresignGet(ctx, key, time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			r, e := http.Get(link)
			if e != nil {
				t.Fatal("signed GET unavailable")
			}
			defer r.Body.Close()
			got, e := io.ReadAll(r.Body)
			if e != nil || r.StatusCode != 200 || string(got) != "private" {
				t.Fatal("signed GET mismatch", r.StatusCode)
			}
		})
	}
}
