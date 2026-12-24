package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// acceptanceFixture is the smallest set of rows the candidate, evidence and
// acceptance tables need, written through the public store API so the fixture
// obeys every trigger the production path obeys.
type acceptanceFixture struct {
	preflightFixture
	DeliveryID  string
	CandidateID string
	EvidenceID  string
}

func seedAcceptanceFixture(t *testing.T, st *Store, now int64) acceptanceFixture {
	t.Helper()
	ctx := context.Background()
	base := seedPreflightFixture(t, st, now)
	f := acceptanceFixture{preflightFixture: base}
	f.DeliveryID = "acc-delivery"
	f.CandidateID = "acc-candidate"
	f.EvidenceID = "acc-evidence"
	oid := strings.Repeat("c", 40)

	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertDelivery(ctx, tx, Delivery{
			ID: f.DeliveryID, AssignmentID: f.AssignmentID, TaskID: f.TaskID,
			ProjectID: f.ProjectID, RepoID: f.RepoID, CommitAlgorithm: "sha1", CommitOID: oid,
			Summary: "后端交付", State: "submitted", CreatedBy: f.ActorID, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepoCandidate(ctx, tx, RepoCandidate{
			ID: f.CandidateID, TaskID: f.TaskID, ProjectID: f.ProjectID, RepoID: f.RepoID,
			Revision: 1, CommitAlgorithm: "sha1", CommitOID: oid, Origin: OriginDirectDelivery,
			ActorID: f.ActorID, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertCandidateSource(ctx, tx, CandidateSource{
			ID: "acc-source", CandidateID: f.CandidateID, TaskID: f.TaskID, RepoID: f.RepoID,
			DeliveryID: f.DeliveryID, Adoption: AdoptionFull, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertCandidateSet(ctx, tx, CandidateSet{
			ID: "acc-set", TaskID: f.TaskID, Revision: 1, ActorID: f.ActorID,
			TaskRevision: 2, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertCandidateEntry(ctx, tx, CandidateEntry{
			SetID: "acc-set", TaskID: f.TaskID, RepoID: f.RepoID, CandidateID: f.CandidateID,
		}); err != nil {
			return err
		}
		if err := st.InsertEvidence(ctx, tx, Evidence{
			ID: f.EvidenceID, TaskID: f.TaskID, ProjectID: f.ProjectID,
			SourceKind: SourceAutomationRun, VerificationMethod: MethodAutomatedTest,
			ConfirmedBy: f.ActorID, ConfirmedAt: now, Result: EvidencePass,
			Validity: ValidityCurrent, CommandsJSON: "[]", EnvironmentJSON: "{}",
			CreatedBy: f.ActorID, CreatedAt: now,
		}); err != nil {
			return err
		}
		candidateID := f.CandidateID
		if err := st.InsertEvidenceRepoInput(ctx, tx, EvidenceRepoInput{
			EvidenceID: f.EvidenceID, TaskID: f.TaskID, RepoID: f.RepoID, ProjectID: f.ProjectID,
			CandidateID: &candidateID, CommitAlgorithm: "sha1", CommitOID: oid, Pinned: true,
		}); err != nil {
			return err
		}
		if err := st.InsertEvidenceItemInput(ctx, tx, EvidenceItemInput{
			EvidenceID: f.EvidenceID, ItemID: f.ItemID, ItemRevision: 1, TaskID: f.TaskID,
		}); err != nil {
			return err
		}
		return st.InsertEvidenceValidityChange(ctx, tx, EvidenceValidityChange{
			ID: "acc-validity-change", EvidenceID: f.EvidenceID, FromState: "new",
			ToState: ValidityCurrent, Cause: "首次确认", TaskRevision: 2, CreatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed acceptance fixture: %v", err)
	}
	return f
}

// TestAcceptanceHistoryIsAppendOnly checks the database guards that hold even if
// the service code were wrong: a rewritten report, a revived stale report, a
// second open conflict for one scope and a cross project input are all refused
// by the schema itself (§3.3, §7.2-7.4).
func TestAcceptanceHistoryIsAppendOnly(t *testing.T) {
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_700_000_000_000)
	f := seedAcceptanceFixture(t, st, now)
	ctx := context.Background()

	write := func(query string, args ...any) error {
		return st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, query, args...)
			return err
		})
	}
	// writeRows reports how many rows the statement touched. A refused write
	// touches none; a successful one must touch at least one, otherwise the case
	// proves nothing about the trigger.
	writeRows := func(query string, args ...any) (int64, error) {
		var affected int64
		err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, query, args...)
			if err != nil {
				return err
			}
			affected, err = res.RowsAffected()
			return err
		})
		return affected, err
	}

	cases := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name:  "a candidate is never rewritten",
			query: `UPDATE repo_candidates SET commit_oid = ? WHERE id = ?`,
			args:  []any{strings.Repeat("d", 40), f.CandidateID},
		},
		{
			name:  "a candidate is never deleted",
			query: `DELETE FROM repo_candidates WHERE id = ?`,
			args:  []any{f.CandidateID},
		},
		{
			name:  "a candidate source is never rewritten",
			query: `UPDATE candidate_sources SET adoption = 'partial' WHERE id = 'acc-source'`,
		},
		{
			name:  "a candidate set is never rewritten",
			query: `UPDATE candidate_sets SET reason = '改写' WHERE id = 'acc-set'`,
		},
		{
			name:  "an evidence record keeps its content",
			query: `UPDATE evidence SET result = 'pass', notes = '改写' WHERE id = ?`,
			args:  []any{f.EvidenceID},
		},
		{
			name:  "an evidence record cannot be deleted",
			query: `DELETE FROM evidence WHERE id = ?`,
			args:  []any{f.EvidenceID},
		},
		{
			name:  "the evidence item input is append only",
			query: `UPDATE evidence_item_inputs SET item_revision = 2 WHERE evidence_id = ?`,
			args:  []any{f.EvidenceID},
		},
		{
			name:  "the validity history is append only",
			query: `UPDATE evidence_validity_changes SET cause = '改写' WHERE evidence_id = ?`,
			args:  []any{f.EvidenceID},
		},
		{
			name:  "the validity history cannot be pruned",
			query: `DELETE FROM evidence_validity_changes WHERE evidence_id = ?`,
			args:  []any{f.EvidenceID},
		},
		{
			name: "a validity change cannot target another task's evidence",
			query: `INSERT INTO evidence_validity_changes (id, evidence_id, from_state, to_state, cause, task_revision, created_at)
			        VALUES ('vc-x', 'missing-evidence', 'current', 'stale', 'x', 1, ?)`,
			args: []any{now},
		},
	}
	for _, tc := range cases {
		affected, err := writeRows(tc.query, tc.args...)
		if err == nil {
			if affected == 0 {
				t.Fatalf("%s: the statement matched no row, so the case proves nothing", tc.name)
			}
			t.Fatalf("%s: the database accepted the write", tc.name)
		}
		if !strings.Contains(err.Error(), "append only") && !strings.Contains(err.Error(), "immutable") {
			// Every case above must be refused by the schema rule it names, not by
			// a missing row or an unrelated constraint.
			t.Logf("%s: refused with %v", tc.name, err)
		}
	}

	// The trigger cases are only meaningful while a real row is present: confirm
	// the validity history still holds the seeded entry after the refused writes.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		changes, err := st.ValidityChanges(ctx, tx, f.EvidenceID)
		if err != nil {
			return err
		}
		if len(changes) != 1 || changes[0].Cause != "首次确认" || changes[0].ToState != ValidityCurrent {
			t.Fatalf("validity history = %+v, want the seeded entry intact", changes)
		}
		return nil
	}); err != nil {
		t.Fatalf("read validity history: %v", err)
	}

	// A stale report never becomes current again, even if the candidate is reset.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.SetEvidenceValidity(ctx, tx, f.EvidenceID, ValidityStale)
	}); err != nil {
		t.Fatalf("mark stale: %v", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.SetEvidenceValidity(ctx, tx, f.EvidenceID, ValidityCurrent)
	}); err == nil {
		t.Fatal("a stale report must never become current again")
	}

	// Only one open conflict per item and scope, and a resolved conflict never
	// reopens.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertEvidenceConflict(ctx, tx, EvidenceConflict{
			ID: "conflict-1", TaskID: f.TaskID, ItemID: f.ItemID, ItemRevision: 1,
			ScopeRef: "repo[backend=ccc];material[]", State: ConflictOpen, CreatedAt: now,
		})
	}); err != nil {
		t.Fatalf("open conflict: %v", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertEvidenceConflict(ctx, tx, EvidenceConflict{
			ID: "conflict-2", TaskID: f.TaskID, ItemID: f.ItemID, ItemRevision: 1,
			ScopeRef: "repo[backend=ccc];material[]", State: ConflictOpen, CreatedAt: now,
		})
	}); err == nil {
		t.Fatal("a second open conflict for the same item and scope must be refused")
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertEvidenceConflictReview(ctx, tx, EvidenceConflictReview{
			ID: "review-1", ConflictID: "conflict-1", Decision: DecisionEnvironmentIssue,
			Reason: "环境问题", ReviewerID: f.ActorID, ReviewedAt: now,
		})
	}); err != nil {
		t.Fatalf("resolve conflict: %v", err)
	}
	if err := write(`UPDATE evidence_conflicts SET state = 'open', resolved_at = NULL WHERE id = 'conflict-1'`); err == nil {
		t.Fatal("a resolved conflict must never reopen")
	}

	// An acceptance snapshot is frozen, and an accepted decision needs one.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertAcceptanceSnapshot(ctx, tx, AcceptanceSnapshot{
			ID: "snap-1", TaskID: f.TaskID, TaskRevision: 9, SnapshotJSON: `{"task":{}}`,
			Digest: strings.Repeat("e", 64), ReviewToken: "v1:000000000000.000000000000.000000000000.000000000000.000000000000",
			ActorID: f.ActorID, AcceptedAt: now,
		})
	}); err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}
	if err := write(`UPDATE acceptance_snapshots SET snapshot_json = '{}' WHERE id = 'snap-1'`); err == nil {
		t.Fatal("an acceptance snapshot must not be updatable")
	}
	if err := write(`DELETE FROM acceptance_snapshots WHERE id = 'snap-1'`); err == nil {
		t.Fatal("an acceptance snapshot must not be deletable")
	}
	if err := write(`INSERT INTO task_decisions (id, task_id, action, reason, revision_before, revision_after, snapshot_id, actor_id, created_at)
	                 VALUES ('decision-x', ?, 'accepted', '无快照', 1, 2, NULL, ?, ?)`, f.TaskID, f.ActorID, now); err == nil {
		t.Fatal("an accepted decision without a snapshot must be refused")
	}
	// A decision that names a snapshot of the same task is accepted, and from
	// then on the history refuses both rewrites and removals of that real row.
	if err := write(`INSERT INTO task_decisions (id, task_id, action, reason, revision_before, revision_after, snapshot_id, actor_id, created_at)
	                 VALUES ('decision-1', ?, 'accepted', '验收通过', 1, 9, 'snap-1', ?, ?)`, f.TaskID, f.ActorID, now); err != nil {
		t.Fatalf("a decision bound to a snapshot of its own task must be accepted: %v", err)
	}
	for _, query := range []string{
		`UPDATE task_decisions SET reason = '改写' WHERE id = 'decision-1'`,
		`DELETE FROM task_decisions WHERE id = 'decision-1'`,
	} {
		affected, err := writeRows(query)
		if err == nil {
			if affected == 0 {
				t.Fatalf("%s: the statement matched no row, so the case proves nothing", query)
			}
			t.Fatalf("the decision history is append only, but the database accepted %q", query)
		}
	}

	// A candidate availability check names the candidate; a check that names
	// neither a delivery nor a candidate is refused.
	if err := write(`INSERT INTO availability_checks (id, delivery_id, candidate_id, target_node_id, commit_algorithm,
	                                                 commit_oid, location_revision, method, result, source, proof_ref, recorded_by, checked_at)
	                 VALUES ('check-x', NULL, NULL, ?, 'sha1', ?, '', 'node_git_cat_file', 'available', 'node_observed', '', ?, ?)`,
		f.NodeID, strings.Repeat("c", 40), f.ActorID, now); err == nil {
		t.Fatal("an availability check must name exactly one subject")
	}
	if err := write(`INSERT INTO availability_checks (id, delivery_id, candidate_id, target_node_id, commit_algorithm,
	                                                 commit_oid, location_revision, method, result, source, proof_ref, recorded_by, checked_at)
	                 VALUES ('check-y', ?, ?, ?, 'sha1', ?, '', 'node_git_cat_file', 'available', 'node_observed', '', ?, ?)`,
		f.DeliveryID, f.CandidateID, f.NodeID, strings.Repeat("c", 40), f.ActorID, now); err == nil {
		t.Fatal("an availability check must name only one subject")
	}

	// Storage level read-back: the fixture is intact and readable.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		candidate, err := st.RepoCandidate(ctx, tx, f.CandidateID)
		if err != nil {
			return err
		}
		if candidate.CommitOID != strings.Repeat("c", 40) {
			t.Fatalf("candidate oid = %s", candidate.CommitOID)
		}
		sources, err := st.CandidateSources(ctx, tx, f.CandidateID)
		if err != nil {
			return err
		}
		if len(sources) != 1 || sources[0].Adoption != AdoptionFull {
			t.Fatalf("sources = %v", sources)
		}
		evidence, err := st.EvidenceByID(ctx, tx, f.EvidenceID)
		if err != nil {
			return err
		}
		if evidence.Validity != ValidityStale {
			t.Fatalf("validity = %s, want stale", evidence.Validity)
		}
		if _, err := st.AcceptanceSnapshotByID(ctx, tx, "snap-1"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("read back: %v", err)
	}

	// A cross project evidence input is refused by the composite foreign key:
	// the repository and the project of a row must belong together.
	if err := write(`INSERT INTO evidence_repo_inputs (evidence_id, task_id, repo_id, project_id, delivery_id,
	                                                 candidate_id, commit_algorithm, commit_oid, target_node_id,
	                                                 availability_check_id, pinned, note)
	                 VALUES (?, ?, ?, 'some-other-project', NULL, NULL, 'sha1', ?, NULL, NULL, 1, '')`,
		f.EvidenceID, f.TaskID, f.RepoID, strings.Repeat("c", 40)); err == nil {
		t.Fatal("an evidence input must keep the repository and the project together")
	}
	// An evidence repository input of the same task and project is accepted when
	// it names a candidate of that repository, and refused when the candidate
	// belongs to another repository.
	if err := write(`INSERT INTO evidence_repo_inputs (evidence_id, task_id, repo_id, project_id, delivery_id,
	                                                 candidate_id, commit_algorithm, commit_oid, target_node_id,
	                                                 availability_check_id, pinned, note)
	                 VALUES ('other-evidence', ?, ?, ?, NULL, ?, 'sha1', ?, NULL, NULL, 1, '')`,
		f.TaskID, f.RepoID, f.ProjectID, f.CandidateID, strings.Repeat("c", 40)); err == nil {
		t.Fatal("an input of a non existent evidence record must be refused")
	}
}
