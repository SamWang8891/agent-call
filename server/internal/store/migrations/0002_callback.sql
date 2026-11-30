-- Callback: when the user heard a missed call later, and what they answered.
ALTER TABLE calls ADD COLUMN callback_at INTEGER;
ALTER TABLE calls ADD COLUMN callback_result_json TEXT;
CREATE INDEX calls_device_missed ON calls (device_id, end_reason, callback_at, created_at);
