-- +goose Up

INSERT INTO sources (id, code, name, mode, enabled, launch_order)
VALUES ('109aae09-f66b-4f17-840a-44e30c6f2c2a', 'icij', 'ICIJ Offshore Leaks', 'bulk', FALSE, 10)
ON CONFLICT (code) DO NOTHING;

-- +goose Down

UPDATE sources SET enabled = FALSE, updated_at = NOW()
WHERE id = '109aae09-f66b-4f17-840a-44e30c6f2c2a' AND code = 'icij';
