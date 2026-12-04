package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
)

const imageRepository = "ghcr.io/life-ustc/static-import-bridge"
const imageSource = "https://github.com/Life-USTC/static-import-bridge"

type Docker func(...string) ([]byte, error)

func DockerCLI(ctx context.Context) Docker {
	return func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	}
}
func containerImages(docker Docker, filters ...string) (map[string]bool, error) {
	out, err := docker(append([]string{"ps", "-aq"}, filters...)...)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	images := map[string]bool{}
	if len(ids) == 0 {
		return images, nil
	}
	out, err = docker(append([]string{"inspect"}, ids...)...)
	if err != nil {
		return nil, err
	}
	var containers []struct{ Image string }
	if err = json.Unmarshal(out, &containers); err != nil {
		return nil, err
	}
	for _, c := range containers {
		images[c.Image] = true
	}
	return images, nil
}
func PruneImages(docker Docker, keep map[string]bool) error {
	referenced, err := containerImages(docker)
	if err != nil {
		return err
	}
	for id := range referenced {
		keep[id] = true
	}
	out, err := docker("image", "ls", "-q", "--no-trunc", "--filter", "label=org.opencontainers.image.source="+imageSource)
	if err != nil {
		return err
	}
	ids := strings.Fields(string(out))
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return nil
	}
	out, err = docker(append([]string{"image", "inspect"}, ids...)...)
	if err != nil {
		return err
	}
	var images []struct {
		ID       string `json:"Id"`
		RepoTags []string
	}
	if err = json.Unmarshal(out, &images); err != nil {
		return err
	}
	for _, img := range images {
		if keep[img.ID] {
			continue
		}
		shared := false
		for _, tag := range img.RepoTags {
			if !strings.HasPrefix(tag, imageRepository+":") {
				shared = true
			}
		}
		if shared {
			continue
		}
		targets := img.RepoTags
		if len(targets) == 0 {
			targets = []string{img.ID}
		}
		if _, err = docker(append([]string{"image", "rm"}, targets...)...); err != nil {
			log.Printf("Retained busy bridge image %s", img.ID)
		} else {
			log.Printf("Removed old bridge image %s", img.ID)
		}
	}
	return nil
}
func Update(docker Docker) error {
	if _, err := docker("compose", "-f", "compose.yml", "up", "--detach", "--no-build", "--pull", "always", "--quiet-pull", "--wait", "--wait-timeout", "120"); err != nil {
		return err
	}
	after, err := containerImages(docker, "--filter", "label=com.docker.compose.project=static-import")
	if err != nil {
		return err
	}
	if len(after) == 0 {
		return fmt.Errorf("no bridge containers after update")
	}
	return PruneImages(docker, after)
}
