package admin

import (
	"context"
	"fmt"
	"strings"

	"go.laravel.com/db"

	"halogenhq.dev/halogen/schema"
)

// Searchable selects for profile/model assignment (§39): names
// and platform favicons instead of raw numeric ids the owner
// does not know.

func profileSearchResults(ctx context.Context, search string) ([]schema.SelectOption, error) {
	rows, err := db.From(ctx).QueryContext(ctx,
		`SELECT id, name FROM profiles
		 WHERE name LIKE ? ORDER BY sort_order ASC, id ASC LIMIT 50`,
		"%"+search+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []schema.SelectOption
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out = append(out, schema.SelectOption{
			Value: fmt.Sprint(id), Label: name,
		})
	}
	return out, rows.Err()
}

func modelSearchResults(ctx context.Context, search string) ([]schema.SelectOption, error) {
	pattern := "%" + strings.TrimSpace(search) + "%"
	rows, err := db.From(ctx).QueryContext(ctx,
		`SELECT id, platform, model_id, display_name FROM models
		 WHERE display_name LIKE ? OR model_id LIKE ? OR platform LIKE ?
		 ORDER BY platform ASC, display_name ASC LIMIT 50`,
		pattern, pattern, pattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []schema.SelectOption
	for rows.Next() {
		var id int64
		var platform, modelID, displayName string
		if err := rows.Scan(&id, &platform, &modelID, &displayName); err != nil {
			return nil, err
		}
		image := "/assets/platforms/" + platform
		description := platform + " · " + modelID
		out = append(out, schema.SelectOption{
			Value: fmt.Sprint(id), Label: displayName,
			Description: &description, Image: &image,
		})
	}
	return out, rows.Err()
}

func profileOptionLabels(ctx context.Context, values []string) ([]schema.SelectOption, error) {
	var out []schema.SelectOption
	for _, value := range values {
		var name string
		if err := db.From(ctx).QueryRowContext(ctx,
			"SELECT name FROM profiles WHERE id = ?", value).Scan(&name); err == nil {
			out = append(out, schema.SelectOption{Value: value, Label: name})
		}
	}
	return out, nil
}

func modelOptionLabels(ctx context.Context, values []string) ([]schema.SelectOption, error) {
	var out []schema.SelectOption
	for _, value := range values {
		var platform, modelID, displayName string
		if err := db.From(ctx).QueryRowContext(ctx,
			"SELECT platform, model_id, display_name FROM models WHERE id = ?", value).
			Scan(&platform, &modelID, &displayName); err == nil {
			image := "/assets/platforms/" + platform
			description := platform + " · " + modelID
			out = append(out, schema.SelectOption{
				Value: value, Label: displayName,
				Description: &description, Image: &image,
			})
		}
	}
	return out, nil
}
