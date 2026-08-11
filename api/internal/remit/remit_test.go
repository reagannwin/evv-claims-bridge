package remit

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reagannguyen/evv-claims-bridge/api/internal/model"
)

// fakeSaver records what the service asked storage to do, so the tests can
// assert on the bookkeeping without a database.
type fakeSaver struct {
	started   []string
	finished  []finishCall
	batches   []model.Batch
	saveErr   error
	startErr  error
	upserted  int
	nextRunID int64
}

type finishCall struct {
	id                int64
	fetched, upserted int
	err               error
}

func (f *fakeSaver) StartIngestRun(_ context.Context, source string) (int64, time.Time, error) {
	if f.startErr != nil {
		return 0, time.Time{}, f.startErr
	}
	f.started = append(f.started, source)
	f.nextRunID++
	return f.nextRunID, time.Now().UTC(), nil
}

func (f *fakeSaver) FinishIngestRun(_ context.Context, id int64, fetched, upserted int, runErr error) error {
	f.finished = append(f.finished, finishCall{id, fetched, upserted, runErr})
	return nil
}

func (f *fakeSaver) SaveBatch(_ context.Context, b model.Batch) (int, error) {
	if f.saveErr != nil {
		return 0, f.saveErr
	}
	f.batches = append(f.batches, b)
	if f.upserted > 0 {
		return f.upserted, nil
	}
	return b.Len(), nil
}

func sampleFile(t *testing.T) io.Reader {
	t.Helper()
	b, err := os.ReadFile("../edi/testdata/sample.835")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return strings.NewReader(string(b))
}

func TestIngestPersistsAndReports(t *testing.T) {
	saver := &fakeSaver{}
	svc := New(saver, nil)

	res, err := svc.Ingest(context.Background(), "march.835", sampleFile(t))
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}

	if res.Remittances != 1 {
		t.Errorf("remittances = %d, want 1", res.Remittances)
	}
	if res.Claims != 4 {
		t.Errorf("claims = %d, want 4", res.Claims)
	}
	// Two outright denials and two short payments: all four need a look.
	if res.Denied != 4 {
		t.Errorf("denied = %d, want 4", res.Denied)
	}
	if res.PaidTotal != 707.55 {
		t.Errorf("payment total = %v, want 707.55", res.PaidTotal)
	}
	if len(res.TraceNumbers) != 1 || res.TraceNumbers[0] != "EFT20260301A" {
		t.Errorf("trace numbers = %v", res.TraceNumbers)
	}
	if res.Upserted == 0 {
		t.Error("upserted = 0, want the batch size")
	}
	if res.Counts["Claim"] != 4 {
		t.Errorf("counts = %v", res.Counts)
	}
	if res.DurationMillis < 0 {
		t.Errorf("duration = %d", res.DurationMillis)
	}

	if len(saver.started) != 1 || saver.started[0] != "835:march.835" {
		t.Errorf("started = %v, want the labelled source", saver.started)
	}
	if len(saver.finished) != 1 {
		t.Fatalf("finished %d runs, want 1", len(saver.finished))
	}
	if saver.finished[0].err != nil {
		t.Errorf("run finished with error: %v", saver.finished[0].err)
	}
	if len(saver.batches) != 1 {
		t.Fatalf("saved %d batches, want 1 — a remittance is one transaction", len(saver.batches))
	}
}

func TestIngestWithoutLabel(t *testing.T) {
	saver := &fakeSaver{}
	svc := New(saver, nil)
	if _, err := svc.Ingest(context.Background(), "", sampleFile(t)); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if saver.started[0] != "835" {
		t.Errorf("source = %q, want 835", saver.started[0])
	}
}

// A file with no claim payments is a real thing a payer sends. It is not a
// crash, and it is not a success either.
func TestIngestFileWithNoClaims(t *testing.T) {
	saver := &fakeSaver{}
	svc := New(saver, nil)

	body := "ST*835*0001~BPR*I*0.00*C*NON~TRN*1*NOPAY~SE*4*0001~"
	_, err := svc.Ingest(context.Background(), "empty", strings.NewReader(body))
	if !errors.Is(err, ErrNoClaims) {
		t.Fatalf("err = %v, want ErrNoClaims", err)
	}
	if len(saver.batches) != 0 {
		t.Error("nothing should have been saved")
	}
	if len(saver.finished) != 1 || saver.finished[0].err == nil {
		t.Error("the run should be recorded as failed")
	}
}

// An unreadable file must still close its ingest run, otherwise the runs list
// shows a run that started and never ended.
func TestIngestRecordsFailedRun(t *testing.T) {
	saver := &fakeSaver{}
	svc := New(saver, nil)

	_, err := svc.Ingest(context.Background(), "junk", strings.NewReader("this is not an EDI file"))
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(saver.finished) != 1 {
		t.Fatalf("finished %d runs, want 1", len(saver.finished))
	}
	if saver.finished[0].err == nil {
		t.Error("the failure should be recorded on the run")
	}
}

func TestIngestPropagatesSaveFailure(t *testing.T) {
	boom := errors.New("database is on fire")
	saver := &fakeSaver{saveErr: boom}
	svc := New(saver, nil)

	_, err := svc.Ingest(context.Background(), "x", sampleFile(t))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the save error", err)
	}
	if len(saver.finished) != 1 || saver.finished[0].err == nil {
		t.Error("the run should be recorded as failed")
	}
}

func TestIngestStartFailureIsReported(t *testing.T) {
	boom := errors.New("cannot start")
	svc := New(&fakeSaver{startErr: boom}, nil)
	if _, err := svc.Ingest(context.Background(), "x", sampleFile(t)); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the start error", err)
	}
}

// The batch reaching storage must carry the claims, and must not carry visits
// the file never described.
func TestIngestBatchContents(t *testing.T) {
	saver := &fakeSaver{}
	svc := New(saver, nil)
	if _, err := svc.Ingest(context.Background(), "", sampleFile(t)); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	b := saver.batches[0]
	if len(b.Claims) != 4 || len(b.ClaimResponses) != 4 {
		t.Errorf("claims/responses = %d/%d, want 4/4", len(b.Claims), len(b.ClaimResponses))
	}
	if len(b.Visits) != 0 {
		t.Errorf("got %d visits, want none", len(b.Visits))
	}
	for _, c := range b.Claims {
		if c.Source != "835" {
			t.Errorf("claim %s source = %q", c.SubmitterID, c.Source)
		}
	}
}
