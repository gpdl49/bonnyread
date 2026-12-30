ALTER TABLE downloads ADD COLUMN phase_entered_at timestamptz NULL;
ALTER TABLE downloads ADD COLUMN cleanup_pending_since timestamptz NULL;
CREATE INDEX download_phase ON downloads (phase);
