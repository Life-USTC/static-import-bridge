package bridge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUpdateRetentionAndFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{true: "failed update", false: "successful and unchanged updates"}[fail], func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "previous-images.json")
			if err := os.WriteFile(state, []byte(`["previous"]`), 0600); err != nil {
				t.Fatal(err)
			}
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
			err := Update(docker, state)
			if fail {
				if err == nil || len(removed) > 0 {
					t.Fatalf("failure pruned: %v %v", err, removed)
				}
				data, _ := os.ReadFile(state)
				if string(data) != `["previous"]` {
					t.Fatal("rollback changed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = Update(docker, state); err != nil {
				t.Fatal(err)
			}
			want := []string{imageRepository + ":stale", "dangling", imageRepository + ":stale", "dangling"}
			if !reflect.DeepEqual(removed, want) {
				t.Fatalf("removed %v", removed)
			}
			data, err := os.ReadFile(state)
			if err != nil || strings.TrimSpace(string(data)) != `["old"]` {
				t.Fatalf("rollback %s %v", data, err)
			}
		})
	}
}
