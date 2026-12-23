package media

import (
	"context"
	"errors"
	"io"
	"time"
)

// Observation contains only bounded labels and numeric measurements. Entry is
// the time to enter a repository callback, including pool and lock waits.
// Bytes is the payload size when known, not a network transfer counter.
type Observation struct {
	Operation, Outcome        string
	Duration, Entry           time.Duration
	Bytes                     int64
	Examined, Removed, Failed int
}

type observer func(Observation)

func (f observer) emit(start time.Time, o Observation, err error) {
	if f == nil {
		return
	}
	// Exporter failures must not change a commit or trigger a retry.
	defer func() { _ = recover() }()
	o.Duration = time.Since(start)
	switch {
	case err == nil:
		if o.Outcome == "" {
			o.Outcome = "ok"
		}
	case errors.Is(err, context.Canceled):
		o.Outcome = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		o.Outcome = "timeout"
	case errors.Is(err, ErrInvalid):
		o.Outcome = "invalid"
	case errors.Is(err, ErrForbidden):
		o.Outcome = "forbidden"
	case errors.Is(err, ErrNotFound):
		o.Outcome = "missing"
	case errors.Is(err, ErrLimit):
		o.Outcome = "limit"
	case errors.Is(err, ErrConflict), errors.Is(err, ErrStale), errors.Is(err, ErrInUse), errors.Is(err, ErrObjectExists), errors.Is(err, ErrWriteConflict):
		o.Outcome = "conflict"
	default:
		o.Outcome = "error"
	}
	f(o)
}

func (s *Service) observeJob(start time.Time, r WorkerResult, err error) {
	outcome := "idle"
	if r.Found {
		switch r.Job.State {
		case JobPending:
			outcome = "retry"
		case JobSucceeded:
			outcome = "succeeded"
			if r.Job.FailureCode == "obsolete" {
				outcome = "obsolete"
			}
		case JobFailed:
			outcome = "failed"
		default:
			outcome = "unfinished"
		}
	}
	s.observe.emit(start, Observation{Operation: "job", Outcome: outcome}, err)
}

// Record entry in the callback, then emit only after the repository returns.
type measuredRepository struct {
	Repository
	observe observer
}

func (r measuredRepository) Read(ctx context.Context, fn func(ReadTx) error) error {
	start := time.Now()
	o := Observation{Operation: "repository.read"}
	err := r.Repository.Read(ctx, func(tx ReadTx) error { o.Entry = time.Since(start); return fn(tx) })
	r.observe.emit(start, o, err)
	return err
}

func (r measuredRepository) Update(ctx context.Context, fn func(WriteTx) error) error {
	start := time.Now()
	o := Observation{Operation: "repository.update"}
	err := r.Repository.Update(ctx, func(tx WriteTx) error { o.Entry = time.Since(start); return fn(tx) })
	r.observe.emit(start, o, err)
	return err
}

func (r measuredRepository) UpdateOwner(ctx context.Context, fn func(context.Context, WriteTx) error) error {
	h, ok := r.Repository.(OwnerTransactions)
	if !ok {
		return r.Update(ctx, func(tx WriteTx) error { return fn(ctx, tx) })
	}
	start := time.Now()
	o := Observation{Operation: "repository.owner"}
	err := h.UpdateOwner(ctx, func(c context.Context, tx WriteTx) error { o.Entry = time.Since(start); return fn(c, tx) })
	r.observe.emit(start, o, err)
	return err
}

func (r measuredRepository) UpdateWithEvents(ctx context.Context, fn func(context.Context, WriteTx) error) error {
	start := time.Now()
	o := Observation{Operation: "repository.update"}
	err := r.Repository.(EventTransactions).UpdateWithEvents(ctx, func(c context.Context, tx WriteTx) error { o.Entry = time.Since(start); return fn(c, tx) })
	r.observe.emit(start, o, err)
	return err
}

type measuredStore struct {
	Store
	observe observer
}

// Preserve optional SDK capabilities and concrete streaming reader types.
func underlyingStore(store Store) Store {
	if m, ok := store.(measuredStore); ok {
		return m.Store
	}
	return store
}

func (m measuredStore) Put(ctx context.Context, key string, src io.Reader, n int64, mime string) error {
	start := time.Now()
	err := m.Store.Put(ctx, key, src, n, mime)
	m.observe.emit(start, Observation{Operation: "storage.put", Bytes: n}, err)
	return err
}

func (m measuredStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	start := time.Now()
	body, err := openObject(ctx, m.Store, key)
	m.observe.emit(start, Observation{Operation: "storage.open"}, err)
	return body, err
}

func (m measuredStore) Delete(ctx context.Context, key string) error {
	start := time.Now()
	err := m.Store.Delete(ctx, key)
	m.observe.emit(start, Observation{Operation: "storage.delete"}, err)
	return err
}
