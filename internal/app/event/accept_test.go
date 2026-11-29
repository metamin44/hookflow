package eventapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metamin44/hookflow/internal/modules/event"
)

type forbiddenDatabase struct {
	begins int
}

func (d *forbiddenDatabase) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	d.begins++
	return nil, errors.New("begin must not be called")
}

func TestNewServiceRequiresDatabase(t *testing.T) {
	if _, err := NewService(nil, Options{}); err == nil {
		t.Fatal("nil database accepted")
	}
	db := &forbiddenDatabase{}
	service, err := NewService(db, Options{})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if service.options.NewID == nil {
		t.Error("default UUIDv7 generator not installed")
	}
	if service.logger == nil {
		t.Error("default logger not installed")
	}
}

// TestAcceptEventRejectsBeforeTransaction proves body validation happens
// before any database work: a parse rejection must not open a transaction.
func TestAcceptEventRejectsBeforeTransaction(t *testing.T) {
	cases := []struct {
		name     string
		input    AcceptInput
		wantCode string
	}{
		{
			name:  "missing organization",
			input: AcceptInput{IdempotencyKey: "key", Body: []byte(`{"event_type":"a.b","payload":{}}`)},
		},
		{
			name:  "missing idempotency key",
			input: AcceptInput{OrganizationID: "01920000-0000-7000-8000-000000000001", Body: []byte(`{"event_type":"a.b","payload":{}}`)},
		},
		{
			name: "non-object document",
			input: AcceptInput{
				OrganizationID: "01920000-0000-7000-8000-000000000001",
				IdempotencyKey: "key",
				Body:           []byte(`[]`),
			},
			wantCode: event.CodeInvalidDocument,
		},
		{
			name: "numeric event type",
			input: AcceptInput{
				OrganizationID: "01920000-0000-7000-8000-000000000001",
				IdempotencyKey: "key",
				Body:           []byte(`{"event_type":1,"payload":{}}`),
			},
			wantCode: event.CodeInvalidEventType,
		},
		{
			name: "non-object payload",
			input: AcceptInput{
				OrganizationID: "01920000-0000-7000-8000-000000000001",
				IdempotencyKey: "key",
				Body:           []byte(`{"event_type":"a.b","payload":[]}`),
			},
			wantCode: event.CodeInvalidDocument,
		},
		{
			name: "duplicate key",
			input: AcceptInput{
				OrganizationID: "01920000-0000-7000-8000-000000000001",
				IdempotencyKey: "key",
				Body:           []byte(`{"event_type":"a.b","payload":{},"payload":{}}`),
			},
			wantCode: event.CodeDuplicateKey,
		},
	}
	db := &forbiddenDatabase{}
	service, err := NewService(db, Options{})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := service.AcceptEvent(context.Background(), tc.input)
			if err == nil {
				t.Fatal("expected rejection, got nil")
			}
			if tc.wantCode == "" {
				return
			}
			var rejection *event.Rejection
			if !errors.As(err, &rejection) {
				t.Fatalf("error %v is not a *event.Rejection", err)
			}
			if rejection.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", rejection.Code, tc.wantCode)
			}
		})
	}
	if db.begins != 0 {
		t.Fatalf("rejections opened %d transactions, want 0", db.begins)
	}
}

type fakeBatchRow struct {
	receivedAt time.Time
}

func (r fakeBatchRow) Scan(dest ...any) error {
	*(dest[0].(*time.Time)) = r.receivedAt
	return nil
}

type fakeBatchResults struct {
	pgx.BatchResults
	receivedAt   time.Time
	execIndex    int
	failAtExec   int
	failErr      error
	closedCalled bool
}

func (r *fakeBatchResults) Exec() (pgconn.CommandTag, error) {
	r.execIndex++
	if r.execIndex == r.failAtExec {
		return pgconn.CommandTag{}, r.failErr
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (r *fakeBatchResults) Query() (pgx.Rows, error) { return nil, errors.New("unexpected query") }
func (r *fakeBatchResults) QueryRow() pgx.Row        { return fakeBatchRow{receivedAt: r.receivedAt} }
func (r *fakeBatchResults) Close() error {
	r.closedCalled = true
	return nil
}

type batchOnlyTx struct {
	pgx.Tx
	results pgx.BatchResults
}

func (t *batchOnlyTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return t.results
}

func TestBuildAndExecuteBatchAlignsIdempotencyLinkAndDestinationErrors(t *testing.T) {
	service, err := NewService(&forbiddenDatabase{}, Options{})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	doc, err := event.Parse([]byte(`{"event_type":"order.created","payload":{"id":1}}`))
	if err != nil {
		t.Fatalf("event.Parse: %v", err)
	}
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	dests := []event.Destination{{
		EndpointID:     "01920000-0000-7000-8000-000000000010",
		SubscriptionID: "01920000-0000-7000-8000-000000000011",
		URL:            "https://example.com/hook",
		Headers:        `{}`,
	}}
	batch, err := service.buildBatch(
		"01920000-0000-7000-8000-000000000001",
		"01920000-0000-7000-8000-000000000002",
		"01920000-0000-7000-8000-000000000003",
		doc, dests, now,
	)
	if err != nil {
		t.Fatalf("buildBatch: %v", err)
	}
	if batch.Len() != 4 {
		t.Fatalf("batch.Len() = %d, want 4 (event, idempotency link, delivery, outbox)", batch.Len())
	}
	// Verify SQL queue order matches executeBatch consumption order 1:1.
	if !strings.Contains(batch.QueuedQueries[0].SQL, "events") {
		t.Fatalf("query[0] = %q, want events insert", batch.QueuedQueries[0].SQL)
	}
	if !strings.Contains(batch.QueuedQueries[1].SQL, "idempotency_records") {
		t.Fatalf("query[1] = %q, want idempotency_records link immediately after event insert", batch.QueuedQueries[1].SQL)
	}
	if !strings.Contains(batch.QueuedQueries[2].SQL, "deliveries") {
		t.Fatalf("query[2] = %q, want deliveries insert", batch.QueuedQueries[2].SQL)
	}
	if !strings.Contains(batch.QueuedQueries[3].SQL, "outbox_messages") {
		t.Fatalf("query[3] = %q, want outbox_messages insert", batch.QueuedQueries[3].SQL)
	}

	// Failing at Exec #2 (delivery snapshot insert) must report "insert delivery snapshot",
	// not "link idempotency record".
	tx := &batchOnlyTx{
		results: &fakeBatchResults{
			receivedAt: now,
			failAtExec: 2,
			failErr:    errors.New("delivery constraint failed"),
		},
	}
	_, err = service.executeBatch(context.Background(), tx, batch, len(dests))
	if err == nil || !strings.Contains(err.Error(), "insert delivery snapshot") {
		t.Fatalf("executeBatch error = %v, want attributed to 'insert delivery snapshot'", err)
	}
}
