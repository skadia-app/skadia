package automation

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// Load once per run, before opening the restricted preview transaction.
func templatePreferences(ctx context.Context, db *database.DB, owner string) (rules.TemplateOptions, error) {
	var opts rules.TemplateOptions
	err := db.Pool.QueryRow(ctx, `SELECT COALESCE(NULLIF(locale,''),'de'),COALESCE(NULLIF(units,''),'metric') FROM users WHERE id=$1`, owner).Scan(&opts.Locale, &opts.Units)
	if err != nil {
		return opts, fmt.Errorf("read rule template preferences: %w", err)
	}
	return opts, nil
}

// Render from the rule's entry snapshot, before composing with earlier edits.
func renderTextChange(change rules.ActivityChange, input map[string]any, opts rules.TemplateOptions) (string, rules.TextEdit) {
	edit, _ := change.Value.(rules.TextEdit)
	if change.Field == "set_name_template" {
		edit.Text, _ = change.Value.(string)
	}
	target := "title"
	if change.Field == "set_description" {
		opts.Multiline = true
		target = "description"
	}
	edit.Text = rules.RenderTemplate(edit.Text, input, opts)
	return target, edit
}
