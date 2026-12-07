-- A minute with less traffic than this counts as idle for the automatic
-- pause of usage mode (docs/controller-konsepsyon.md, section 4.6). Tickets
-- copy it from their plan, like the other limits.
ALTER TABLE plans
	ADD COLUMN idle_threshold_kb_per_min integer NOT NULL DEFAULT 20 CHECK (idle_threshold_kb_per_min >= 0);
ALTER TABLE tickets
	ADD COLUMN idle_threshold_kb_per_min integer NOT NULL DEFAULT 20;
