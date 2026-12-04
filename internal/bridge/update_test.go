package bridge

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestUpdateRetentionAndFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{true: "failed update", false: "successful and unchanged updates"}[fail], func(t *testing.T) {
			current := "old"
			var removed []string
			docker := func(args ...string) ([]byte, error) {
				switch args[0] {
				case "ps":
					if len(args) > 2 {
						return []byte("bridge-container"), nil
					}
					return []byte("bridge-container stopped-container"), nil
				case "inspect":
					rows := []map[string]string{}
					for _, id := range args[1:] {
						image := current
						if id == "stopped-container" {
							image = "stopped"
						}
						rows = append(rows, map[string]string{"Image": image})
					}
					return json.Marshal(rows)
				case "compose":
					if !slices.Contains(args, "--no-build") || !slices.Contains(args, "--wait") {
						t.Fatalf("expected a pull-only deployment with health verification: %v", args)
					}
					if fail {
						return nil, errors.New("unhealthy update")
					}
					current = "new"
					return nil, nil
				case "image":
					switch args[1] {
					case "ls":
						if !strings.Contains(strings.Join(args, " "), "label=org.opencontainers.image.source="+imageSource) {
							t.Fatal("unscoped cleanup")
						}
						return []byte("new old stale stopped shared dangling"), nil
					case "inspect":
						return json.Marshal([]map[string]any{
							{"Id": "new", "RepoTags": []string{imageRepository + ":main"}},
							{"Id": "old", "RepoTags": []string{imageRepository + ":old"}},
							{"Id": "stale", "RepoTags": []string{imageRepository + ":stale"}},
							{"Id": "stopped", "RepoTags": []string{imageRepository + ":stopped"}},
							{"Id": "shared", "RepoTags": []string{imageRepository + ":shared", "other:tag"}},
							{"Id": "dangling", "RepoTags": []string{}},
						})
					case "rm":
						removed = append(removed, strings.Join(args[2:], " "))
						return nil, nil
					}
				}
				t.Fatalf("unexpected docker call %v", args)
				return nil, nil
			}
			err := Update(docker)
			if fail {
				if err == nil || len(removed) > 0 {
					t.Fatalf("failure pruned: %v %v", err, removed)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = Update(docker); err != nil {
				t.Fatal(err)
			}
			want := []string{
				imageRepository + ":old", imageRepository + ":stale", "dangling",
				imageRepository + ":old", imageRepository + ":stale", "dangling",
			}
			if !reflect.DeepEqual(removed, want) {
				t.Fatalf("removed %v", removed)
			}
		})
	}
}
