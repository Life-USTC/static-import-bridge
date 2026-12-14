package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/Life-USTC/static-import-bridge/internal/importer"
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func roomReviewInput(manifestPath, path string) (importer.RoomReviewInput, error) {
	file, err := os.Open(manifestPath)
	if err != nil {
		return importer.RoomReviewInput{}, err
	}
	defer file.Close()
	m, err := snapshot.DecodeManifest(file)
	return importer.RoomReviewInput{Path: path, Manifest: m}, err
}

func reviewRoomsCommand(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("review-rooms", flag.ContinueOnError)
	section := flags.Int64("section", 0, "JW section ID")
	before := flags.String("before", "", "earlier uncompressed SQLite snapshot")
	beforeManifest := flags.String("before-manifest", "", "earlier publication manifest")
	after := flags.String("after", "", "later uncompressed SQLite snapshot")
	afterManifest := flags.String("after-manifest", "", "later publication manifest")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *section <= 0 || *before == "" || *beforeManifest == "" || *after == "" || *afterManifest == "" {
		return errors.New("review-rooms requires -section, -before, -before-manifest, -after and -after-manifest")
	}
	old, err := roomReviewInput(*beforeManifest, *before)
	if err != nil {
		return fmt.Errorf("before manifest: %w", err)
	}
	next, err := roomReviewInput(*afterManifest, *after)
	if err != nil {
		return fmt.Errorf("after manifest: %w", err)
	}
	review, err := importer.ReviewRooms(ctx, old, next, *section)
	if err != nil {
		return err
	}
	output := json.NewEncoder(os.Stdout)
	output.SetIndent("", "  ")
	return output.Encode(review)
}
