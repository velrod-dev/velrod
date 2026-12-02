// Package migrations holds Velrod's SQL schema migrations, compiled into the binary.
//
// Files are named NNNNN_description.sql, numbered in sequence, with "-- +goose Up" and
// "-- +goose Down" sections. Never edit or delete a migration once it has been applied anywhere.
package migrations

import "embed"

// FS holds every migration file.
//
//go:embed *.sql
var FS embed.FS
