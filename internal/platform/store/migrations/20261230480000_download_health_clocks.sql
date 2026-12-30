ALTER TABLE downloads ADD COLUMN phase_entered_at datetime NULL;
ALTER TABLE downloads ADD COLUMN cleanup_pending_since datetime NULL;
CREATE INDEX download_phase ON downloads (phase);
