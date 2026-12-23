//go:build soak

package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Run separately from the race suite. Bound the data set so retained resources
// can be distinguished from intentional growth in the object journal.
func TestMixedSoak(t *testing.T) {
	duration, err := time.ParseDuration(os.Getenv("NVL_SOAK"))
	if err != nil || duration <= 0 {
		t.Fatal("set NVL_SOAK to a positive duration")
	}
	temp := t.TempDir()
	svc, _, _ := setup(t, nil, nil, func(c *media.Config) { c.TempDir = temp })
	a := uploadLogo(t, svc)
	active := attach(t, svc, website, "logo", a.ID)
	pin, err := svc.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(formAPI(t, svc))
	defer api.Close()
	const clients = 100
	transport := &http.Transport{MaxIdleConnsPerHost: clients, MaxIdleConns: clients}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	defer transport.CloseIdleConnections()
	asset := "/assets/" + string(a.ID)
	slot := "/owners/website/home/slots/logo"
	paths := []string{"/assets", asset, asset + "/usages", slot, slot + "/attachments", slot + "/media", "/owners/invoice/" + invoice.ID + "/slots/logo/media", asset}
	var counts [8]atomic.Int64
	var wg sync.WaitGroup
	work, stop := context.WithCancel(t.Context())
	defer stop()
	sample := func() (int, int, uint64) {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		files, _ := os.ReadDir("/dev/fd")
		return runtime.NumGoroutine(), len(files), m.HeapAlloc
	}
	g0, f0, h0 := sample()
	start := time.Now()
	for i := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(i+1), 42))
			tick := time.NewTicker(250 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-work.Done():
					return
				case <-tick.C:
				}
				n := rng.IntN(len(paths))
				method, body := "GET", ""
				if n == 7 {
					method, body = "PATCH", fmt.Sprintf(`{"tags":["batch-%d"]}`, i)
				}
				req, err := http.NewRequest(method, api.URL+paths[n], strings.NewReader(body))
				if err != nil {
					t.Error(err)
					stop()
					return
				}
				if body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				res, err := client.Do(req)
				if err != nil {
					t.Error(err)
					stop()
					return
				}
				b, err := io.ReadAll(res.Body)
				e := res.Body.Close()
				if err != nil || e != nil || res.StatusCode != 200 || !json.Valid(b) {
					t.Errorf("path %d status %d read %v close %v", n, res.StatusCode, err, e)
					stop()
					return
				}
				counts[n].Add(1)
			}
		}()
	}
	interval := time.NewTicker(time.Minute)
	defer interval.Stop()
	end := time.NewTimer(duration)
	defer end.Stop()
	for work.Err() == nil {
		select {
		case <-work.Done():
		case <-end.C:
			stop()
		case <-interval.C:
			g, f, h := sample()
			t.Logf("elapsed=%s goroutines=%d descriptors=%d heap=%d", time.Since(start), g, f, h)
		}
	}
	wg.Wait()
	transport.CloseIdleConnections()
	api.Close()
	for _, x := range []media.Attachment{active, pin} {
		d, err := svc.OpenDownload(ctx, actor, media.DownloadRequest{Owner: x.Owner, Slot: "logo", AttachmentID: x.ID})
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(d.Body)
		e := d.Body.Close()
		if err != nil || e != nil || string(b) != picture(t).String() {
			t.Fatal("source changed", err, e)
		}
	}
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) > 0 {
		t.Fatal("temp leak", len(entries), err)
	}
	var total int64
	for i := range counts {
		n := counts[i].Load()
		total += n
		t.Logf("route %d count %d", i, n)
		if n == 0 {
			t.Error("empty route")
		}
	}
	g, f, h := sample()
	t.Logf("requests=%d elapsed=%s goroutines=%d->%d descriptors=%d->%d heap=%d->%d", total, time.Since(start), g0, g, f0, f, h0, h)
	if g > g0+10 || f > f0+10 || h > h0+(32<<20) {
		t.Error("resources retained after shutdown")
	}
	if duration >= 10*time.Minute && total < 100000 {
		t.Error("too few requests")
	}
}
