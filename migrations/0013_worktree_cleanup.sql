-- 0013 worktree inspection and safe cleanup record (issue #94).
--
-- A worktree row is the record of the scene an attempt owned. Two operations
-- add facts to it without ever deleting a row or rewriting its identity:
--
--   * an inspection records the HEAD it observed and when it looked. The
--     head_oid / head_algorithm columns already exist; head_checked_at says
--     when they were last confirmed. A scene that could not be checked keeps
--     the previous values and is never read as clean.
--   * a cleanup records when the directory was removed, what the cleanup
--     concluded and a one line note. cleaned_at IS NULL means the scene has
--     never been cleaned; it stays NULL when a cleanup was refused (a dirty
--     worktree, a run that is still active) so the scene is kept and the reason
--     is recorded beside it.
--
-- Everything here is additive: the worktrees_no_delete trigger and the
-- worktrees_identity_is_fixed trigger of 0004 stay exactly as they were. The
-- fixed-identity trigger only locks run_id, node_id, branch, canonical_path,
-- path_key and baseline_oid, so head_*, cleaned_at and cleanup_* stay writable.

ALTER TABLE worktrees ADD COLUMN head_checked_at INTEGER;
ALTER TABLE worktrees ADD COLUMN cleaned_at INTEGER;
ALTER TABLE worktrees ADD COLUMN cleanup_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE worktrees ADD COLUMN cleanup_result_json TEXT NOT NULL DEFAULT '{}';
