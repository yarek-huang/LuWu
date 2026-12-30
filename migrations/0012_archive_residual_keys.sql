-- 0012 archive residual keys: an archived node releases the entry point
-- addresses and the managed connection it held (issue #87).
--
-- 0011 moved the live unique keys of repositories, materials, bots and
-- bindings aside when they were archived. Two keys were missed and stayed
-- occupied by archived rows:
--
--   * node_endpoints.connection_ref is one_node_per_endpoint_address: unique
--     across the whole table, so an archived node kept its ssh address and no
--     new node could register it;
--   * managed_node_profiles.connection_ref is managed_node_profile_by_ref:
--     unique across the whole table, so an archived node's managed connection
--     kept its connection reference — and, through the service's own check on
--     host and port, the machine it names — and no new node could be managed
--     there.
--
-- An archived node keeps its rows: the history is what a person reads later.
-- The live unique key moves into an archived_* column under the same
-- convention as 0011 — the live column carries a suffixed placeholder that
-- collides with nothing — and restoring puts the original value back only
-- when no live row took it in the meantime.
--
-- The managed connection registration is pinned and never deleted; only its
-- archive mark is added here, so the trigger that freezes host, port, user,
-- host key, connection reference and node id stays exactly as it was, and so
-- does the no-delete trigger. The unique index becomes partial: two live
-- registrations still cannot share a connection reference, while an archived
-- one no longer holds it.
--
-- The two UPDATE statements at the end only touch rows that were already
-- archived before this migration: without them an old archive would keep
-- holding its address forever. They apply exactly what the store's archive
-- path applies from here on, and they run before the partial unique index is
-- relied upon, so no live pair is ever renumbered.

ALTER TABLE node_endpoints ADD COLUMN archived_connection_ref TEXT;

ALTER TABLE managed_node_profiles ADD COLUMN archived_at INTEGER;

DROP INDEX managed_node_profile_by_ref;
CREATE UNIQUE INDEX managed_node_profile_by_ref
    ON managed_node_profiles (connection_ref) WHERE archived_at IS NULL;

-- Backfill: an endpoint of an already archived node releases its address. The
-- placeholder names the row, so it cannot collide with another endpoint.
UPDATE node_endpoints
   SET archived_connection_ref = connection_ref,
       connection_ref = 'archived:' || id || ':' || connection_ref
 WHERE archived_connection_ref IS NULL
   AND node_id IN (SELECT id FROM nodes WHERE archived_at IS NOT NULL);

-- Backfill: an already archived node's managed connection is marked archived
-- with the same timestamp its node carries. The pinned trigger does not cover
-- archived_at, and nothing else on the row changes.
UPDATE managed_node_profiles
   SET archived_at = (SELECT n.archived_at FROM nodes n WHERE n.id = managed_node_profiles.node_id)
 WHERE archived_at IS NULL
   AND node_id IN (SELECT id FROM nodes WHERE archived_at IS NOT NULL);
