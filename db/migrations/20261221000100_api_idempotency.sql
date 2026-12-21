-- migrate:up
SET LOCAL lock_timeout = '5s';

CREATE TABLE api_idempotency (
  user_id          uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
  key              uuid NOT NULL,
  request_hash     bytea NOT NULL,
  state            text NOT NULL CHECK (state IN ('processing', 'completed')),
  response_status  integer,
  response_headers jsonb,
  response_body    bytea,
  created_at       timestamptz NOT NULL DEFAULT now(),
  expires_at       timestamptz NOT NULL,
  PRIMARY KEY (user_id, key),
  CHECK ((state = 'completed') = (response_status IS NOT NULL AND response_headers IS NOT NULL AND response_body IS NOT NULL))
);
CREATE INDEX api_idempotency_expiry_idx ON api_idempotency (expires_at);

-- migrate:down
SET LOCAL lock_timeout = '5s';
DROP TABLE api_idempotency;
