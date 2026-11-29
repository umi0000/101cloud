ALTER TABLE usage_charges
  ADD INDEX ix_usage_charges_session_status (session_id, status),
  ALGORITHM=INPLACE, LOCK=NONE;
