CREATE TABLE hold_groups (
    id uuid PRIMARY KEY,
    event_id uuid NOT NULL,
    user_id uuid NOT NULL,
    sector_id uuid NOT NULL,
    size smallint NOT NULL CHECK (size BETWEEN 1 AND 4),
    row_no int NOT NULL CHECK (row_no > 0),
    first_no int NOT NULL CHECK (first_no > 0),
    idempotency_key text NOT NULL,
    UNIQUE (event_id, user_id, idempotency_key)
);
COMMENT ON TABLE hold_groups IS 'booking: исходный запрос на соседние места и выбранный отрезок';
ALTER TABLE holds ADD COLUMN group_id uuid REFERENCES hold_groups (id);
CREATE INDEX holds_group_idx ON holds (group_id) WHERE group_id IS NOT NULL;
