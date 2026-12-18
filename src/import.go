package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
)

// runImport implements `series import --user <name> [--kind series] <file.json>`.
func runImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	user := fs.String("user", "", "user whose entries are replaced (must exist)")
	kind := fs.String("kind", kindSeries, "series or manga")
	db := fs.String("db", dbPath, "path to the SQLite database")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: series import --user <name> [--kind series] [--db data/series.db] <file.json>")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *user == "" || fs.NArg() != 1 {
		fs.Usage()
		return errors.New("--user and exactly one file are required")
	}
	if !validKind(*kind) {
		return fmt.Errorf("unknown kind %q", *kind)
	}

	raw, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	var in []mediaIn
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("parse %s: %w", fs.Arg(0), err)
	}
	entries := make([]Media, 0, len(in))
	for _, e := range in {
		entries = append(entries, e.toMedia(*kind))
	}

	store, err := initStorage(*db)
	if err != nil {
		return err
	}
	defer store.Close()

	uid, _, found, err := getUser(store, *user)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("user %q does not exist; register first", *user)
	}

	res, err := importMedia(context.Background(), store, newProviders()[*kind], uid, *kind, entries)
	if err != nil {
		return fmt.Errorf("import aborted, nothing changed for %s (looked up %d): %w", *user, res.LookedUp, err)
	}
	fmt.Printf("imported %d, removed %d, looked up %d\n", res.Imported, res.Removed, res.LookedUp)
	return nil
}
