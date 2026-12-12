-- +goose Up

INSERT INTO sources (id, code, name, mode, enabled, launch_order)
VALUES ('3f36b0d7-de10-4330-85d5-a6015b8b73fd', 'kase', 'KASE', 'file', FALSE, 20)
ON CONFLICT (code) DO NOTHING;

-- +goose Down

UPDATE sources SET enabled = FALSE, updated_at = NOW()
WHERE id = '3f36b0d7-de10-4330-85d5-a6015b8b73fd' AND code = 'kase';
