-- Where each service's card sits on its project's canvas, in pixels from its origin, on the canvas' 16 px grid.

-- +goose Up
ALTER TABLE services
    ADD COLUMN canvas_x integer NOT NULL DEFAULT 0,
    ADD COLUMN canvas_y integer NOT NULL DEFAULT 0;

-- Lay out services that existed before the canvas, in a grid as new ones are placed
WITH placed AS (
    SELECT id, row_number() OVER (PARTITION BY project_id ORDER BY lower(name), id) - 1 AS cell
    FROM services
)
UPDATE services s
SET canvas_x = ((placed.cell % 3) * 320)::integer,
    canvas_y = ((placed.cell / 3) * 224)::integer
FROM placed
WHERE placed.id = s.id;

ALTER TABLE services
    ADD CONSTRAINT services_canvas_x_check CHECK (canvas_x BETWEEN -1000000 AND 1000000 AND canvas_x % 16 = 0),
    ADD CONSTRAINT services_canvas_y_check CHECK (canvas_y BETWEEN -1000000 AND 1000000 AND canvas_y % 16 = 0);

-- +goose Down
ALTER TABLE services
    DROP CONSTRAINT services_canvas_y_check,
    DROP CONSTRAINT services_canvas_x_check,
    DROP COLUMN canvas_y,
    DROP COLUMN canvas_x;
