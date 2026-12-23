package s3store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestChecksumRead(t *testing.T) {
	for _, algorithm := range []string{"SHA256", "CRC32", "CRC32C"} {
		for _, n := range []int{1, 512, 32768, 32769, 65536} {
			for _, change := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/altered-%v", algorithm, n, change), func(t *testing.T) {
					data := strings.Repeat("x", n)
					sha := sha256.Sum256([]byte(data))
					sum := sha[:]
					if algorithm != "SHA256" {
						table := crc32.IEEETable
						if algorithm == "CRC32C" {
							table = crc32.MakeTable(crc32.Castagnoli)
						}
						sum = binary.BigEndian.AppendUint32(nil, crc32.Checksum([]byte(data), table))
					}
					if change {
						data = "y" + data[1:]
					}
					calls := 0
					client := s3.New(s3.Options{
						ResponseChecksumValidation: aws.ResponseChecksumValidationWhenSupported,
						Region:                     "us-east-1", UsePathStyle: true, BaseEndpoint: aws.String("https://media.invalid"), Credentials: aws.AnonymousCredentials{},
						HTTPClient: sdkTransport(func(req *http.Request) (*http.Response, error) {
							calls++
							h := http.Header{}
							h.Set("x-amz-checksum-"+algorithm, base64.StdEncoding.EncodeToString(sum))
							h.Set("Content-Length", fmt.Sprint(n))
							if req.Method != "GET" || req.Header.Get("X-Amz-Checksum-Mode") != "ENABLED" {
								t.Error("expected SDK checksum negotiation")
							}
							return &http.Response{StatusCode: 200, Status: "200 OK", Header: h, ContentLength: int64(n), Body: io.NopCloser(strings.NewReader(data)), Request: req}, nil
						}),
					})
					st, e := New(client, "media-fixture")
					if e != nil {
						t.Fatal(e)
					}
					r, e := st.Open(context.Background(), "doc.pdf")
					if e != nil {
						t.Fatal(e)
					}
					got, e := io.ReadAll(io.LimitReader(r, int64(n)+1))
					closeErr := r.Close()
					if calls != 1 || ((e != nil || closeErr != nil) != change) || !change && string(got) != data {
						t.Fatalf("calls=%d read=%d error=%v close=%v", calls, len(got), e, closeErr)
					}
				})
			}
		}
	}
}
