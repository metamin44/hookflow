package audit

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestAuditValidators(t *testing.T) {
	for _, valid := range []string{ActorUser, ActorAPIKey, ActorSystem, ActorService} {
		if !IsActorType(valid) {
			t.Fatalf("IsActorType(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "admin", "API_KEY", "user "} {
		if IsActorType(invalid) {
			t.Fatalf("IsActorType(%q) = true, want false", invalid)
		}
	}

	for _, valid := range []string{
		TargetEndpoint, TargetSubscription, TargetOrganizationSubscription,
		TargetAPIKey, TargetDelivery,
		TargetUser, TargetOrganizationMember, TargetSession, TargetInvitation,
	} {
		if !IsTargetType(valid) {
			t.Fatalf("IsTargetType(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "organization", "member", "endpoint*", "Endpoint"} {
		if IsTargetType(invalid) {
			t.Fatalf("IsTargetType(%q) = true, want false", invalid)
		}
	}

	for _, valid := range []string{"endpoint.created", "organization_subscription.plan_changed", "a", strings.Repeat("a", MaxActionLength)} {
		if !ValidAction(valid) {
			t.Fatalf("ValidAction(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "endpoint.*", "Endpoint.created", "endpoint created", "endpoint/created", strings.Repeat("a", MaxActionLength+1)} {
		if ValidAction(invalid) {
			t.Fatalf("ValidAction(%q) = true, want false", invalid)
		}
	}
}

func TestBuildListQueryPatterns(t *testing.T) {
	const (
		orgID    = "019a0000-0000-7000-8000-000000000001"
		actorID  = "019a0000-0000-7000-8000-000000000002"
		targetID = "019a0000-0000-7000-8000-000000000003"
		cursorID = "019a0000-0000-7000-8000-000000000004"
	)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	to := from.Add(24 * time.Hour)
	after := from.Add(12 * time.Hour)

	cases := []struct {
		name         string
		filter       Filter
		afterTime    *time.Time
		afterID      string
		limit        int
		wantClauses  []string
		forbidClause []string
		wantArgsLen  int
	}{
		{
			name:         "P1 timeline with window and cursor",
			filter:       Filter{OccurredFrom: &from, OccurredTo: &to},
			afterTime:    &after,
			afterID:      cursorID,
			limit:        50,
			wantClauses:  []string{"a.organization_id = $1::uuid", "a.occurred_at >= $2::timestamptz", "a.occurred_at < $3::timestamptz", "(a.occurred_at, a.id) < ($4::timestamptz, $5::uuid)", "ORDER BY a.occurred_at DESC, a.id DESC LIMIT $6"},
			forbidClause: []string{"IS NULL OR", "a.action =", "a.target_type =", "a.actor_type ="},
			wantArgsLen:  6,
		},
		{
			name:         "P2 action filter",
			filter:       Filter{Action: "endpoint.updated"},
			limit:        25,
			wantClauses:  []string{"a.organization_id = $1::uuid", "a.action = $2::text", "ORDER BY a.occurred_at DESC, a.id DESC LIMIT $3"},
			forbidClause: []string{"IS NULL OR", "a.target_type ="},
			wantArgsLen:  3,
		},
		{
			name:         "P3 target_type and target_id filter",
			filter:       Filter{TargetType: TargetEndpoint, TargetID: targetID},
			limit:        50,
			wantClauses:  []string{"a.target_type = $2::text", "a.target_id = $3::uuid", "ORDER BY a.occurred_at DESC, a.id DESC LIMIT $4"},
			forbidClause: []string{"IS NULL OR", "a.action ="},
			wantArgsLen:  4,
		},
		{
			name:         "P4 target_type only filter",
			filter:       Filter{TargetType: TargetSubscription},
			limit:        50,
			wantClauses:  []string{"a.target_type = $2::text", "ORDER BY a.occurred_at DESC, a.id DESC LIMIT $3"},
			forbidClause: []string{"a.target_id =", "IS NULL OR"},
			wantArgsLen:  3,
		},
		{
			name:         "P5 actor filters",
			filter:       Filter{ActorType: ActorAPIKey, ActorID: actorID},
			limit:        50,
			wantClauses:  []string{"a.actor_type = $2::text", "a.actor_id = $3::uuid", "ORDER BY a.occurred_at DESC, a.id DESC LIMIT $4"},
			forbidClause: []string{"IS NULL OR"},
			wantArgsLen:  4,
		},
		{
			name:        "P6 combined action and target filters",
			filter:      Filter{Action: "endpoint.paused", TargetType: TargetEndpoint, TargetID: targetID},
			limit:       100,
			wantClauses: []string{"a.action = $2::text", "a.target_type = $3::text", "a.target_id = $4::uuid", "LIMIT $5"},
			wantArgsLen: 5,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query, args := buildListQuery(orgID, tc.filter, tc.afterTime, tc.afterID, tc.limit)
			if !strings.Contains(query, "host(a.ip)") {
				t.Fatalf("query missing host(a.ip): %s", query)
			}
			selectHead, _, _ := strings.Cut(query, "FROM audit_logs")
			if strings.Contains(selectHead, "organization_id") {
				t.Fatalf("SELECT list leaked organization_id: %s", selectHead)
			}
			for _, want := range tc.wantClauses {
				if !strings.Contains(query, want) {
					t.Fatalf("query missing clause %q:\n%s", want, query)
				}
			}
			for _, forbid := range tc.forbidClause {
				if strings.Contains(query, forbid) {
					t.Fatalf("query unexpectedly contained %q:\n%s", forbid, query)
				}
			}
			if len(args) != tc.wantArgsLen {
				t.Fatalf("args len = %d, want %d", len(args), tc.wantArgsLen)
			}
			if args[len(args)-1] != tc.limit+1 {
				t.Fatalf("limit arg = %v, want %d", args[len(args)-1], tc.limit+1)
			}
		})
	}
}

func TestListPageScanningAndTrimming(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	t2 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	actorID := "019a0000-0000-7000-8000-000000000011"
	targetType := TargetEndpoint
	targetID := "019a0000-0000-7000-8000-000000000012"
	ip := "203.0.113.10"
	ua := "hookflow-sdk/1.0"

	t.Run("trims limit+1 row, normalizes UTC, defaults empty metadata", func(t *testing.T) {
		rows := &fakeAuditRows{
			data: [][]any{
				{"id-1", ActorAPIKey, &actorID, "endpoint.created", &targetType, &targetID, &ip, &ua, []byte(`{"fields":["url"]}`), t1},
				{"id-2", ActorService, (*string)(nil), "apikey.revoked", (*string)(nil), (*string)(nil), (*string)(nil), (*string)(nil), nil, t2},
				{"id-3", ActorService, (*string)(nil), "apikey.created", (*string)(nil), (*string)(nil), (*string)(nil), (*string)(nil), []byte(`{}`), t2},
			},
		}
		q := &fakeReadQuerier{rows: rows}
		got, hasMore, err := ListPage(context.Background(), q, "org-1", Filter{}, nil, "", 2)
		if err != nil {
			t.Fatalf("ListPage() error = %v", err)
		}
		if !hasMore || len(got) != 2 {
			t.Fatalf("got %d entries hasMore=%v, want 2 true", len(got), hasMore)
		}
		if got[0].OccurredAt.Location() != time.UTC || !got[0].OccurredAt.Equal(t1.UTC()) {
			t.Fatalf("OccurredAt = %v (%v), want UTC", got[0].OccurredAt, got[0].OccurredAt.Location())
		}
		if string(got[0].Metadata) != `{"fields":["url"]}` {
			t.Fatalf("Metadata[0] = %s", got[0].Metadata)
		}
		if string(got[1].Metadata) != `{}` {
			t.Fatalf("Metadata[1] = %q, want {}", got[1].Metadata)
		}
		if got[1].ActorID != nil || got[1].IP != nil || got[1].UserAgent != nil {
			t.Fatalf("expected nil optional fields on row 2, got %+v", got[1])
		}
	})

	t.Run("exact limit sets hasMore false", func(t *testing.T) {
		rows := &fakeAuditRows{
			data: [][]any{
				{"id-1", ActorAPIKey, &actorID, "endpoint.created", &targetType, &targetID, &ip, &ua, []byte(`{}`), t1},
			},
		}
		got, hasMore, err := ListPage(context.Background(), &fakeReadQuerier{rows: rows}, "org-1", Filter{}, nil, "", 1)
		if err != nil || hasMore || len(got) != 1 {
			t.Fatalf("got=%d hasMore=%v err=%v", len(got), hasMore, err)
		}
	})

	t.Run("query error propagates", func(t *testing.T) {
		wantErr := errors.New("boom")
		if _, _, err := ListPage(context.Background(), &fakeReadQuerier{err: wantErr}, "org-1", Filter{}, nil, "", 50); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

type fakeReadQuerier struct {
	rows pgx.Rows
	err  error
}

func (f *fakeReadQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return f.rows, f.err
}

type fakeAuditRows struct {
	data [][]any
	idx  int
	err  error
}

func (r *fakeAuditRows) Close()                                       {}
func (r *fakeAuditRows) Err() error                                   { return r.err }
func (r *fakeAuditRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeAuditRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeAuditRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeAuditRows) RawValues() [][]byte                          { return nil }
func (r *fakeAuditRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeAuditRows) TypeMap() *pgtype.Map                         { return nil }

func (r *fakeAuditRows) Next() bool {
	if r.idx >= len(r.data) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeAuditRows) Scan(dest ...any) error {
	row := r.data[r.idx-1]
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		sv := reflect.ValueOf(row[i])
		if row[i] == nil {
			dv.Elem().Set(reflect.Zero(dv.Elem().Type()))
			continue
		}
		dv.Elem().Set(sv)
	}
	return nil
}
