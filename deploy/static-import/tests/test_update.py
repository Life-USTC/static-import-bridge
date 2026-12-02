from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).parents[1]))
from update import REPOSITORY, prune_images, update


class UpdateTests(unittest.TestCase):
    def test_failed_update_never_prunes_or_changes_rollback(self):
        with tempfile.TemporaryDirectory() as directory:
            state = Path(directory) / "previous-images.json"
            state.write_text('["previous"]')
            with patch("update.container_images", return_value={"current"}), patch(
                "update.docker", side_effect=subprocess.CalledProcessError(1, "docker")
            ), patch("update.prune_images") as prune:
                with self.assertRaises(subprocess.CalledProcessError):
                    update(state)
                prune.assert_not_called()
                self.assertEqual(json.loads(state.read_text()), ["previous"])

    def test_update_retains_old_release_across_unchanged_timer_runs(self):
        with tempfile.TemporaryDirectory() as directory:
            state = Path(directory) / "previous-images.json"
            with patch("update.container_images", side_effect=[{"old"}, {"new"}, {"new"}, {"new"}]), patch(
                "update.docker", return_value=""
            ), patch("update.prune_images") as prune:
                update(state)
                update(state)
                self.assertEqual(json.loads(state.read_text()), ["old"])
                self.assertEqual(prune.call_count, 2)
                prune.assert_called_with({"new", "old"})

    def test_cleanup_is_scoped_and_preserves_all_container_images(self):
        images = [
            {"Id": "current", "RepoTags": [REPOSITORY + ":main"]},
            {"Id": "previous", "RepoTags": [REPOSITORY + ":previous"]},
            {"Id": "stopped", "RepoTags": [REPOSITORY + ":stopped"]},
            {"Id": "shared", "RepoTags": [REPOSITORY + ":shared", "other:tag"]},
            {"Id": "old", "RepoTags": [REPOSITORY + ":old"]},
            {"Id": "dangling", "RepoTags": []},
        ]
        with patch("update.container_images", return_value={"stopped"}), patch(
            "update.inspect_images", return_value=images
        ), patch("update.docker", return_value="ids") as docker:
            prune_images({"current", "previous"})
            removals = [call.args for call in docker.call_args_list if call.args[:2] == ("image", "rm")]
            self.assertEqual(removals, [("image", "rm", REPOSITORY + ":old"), ("image", "rm", "dangling")])
            self.assertIn("label=org.opencontainers.image.source=https://github.com/Life-USTC/static-import-bridge", docker.call_args_list[0].args)

    def test_no_containers_after_update_does_not_prune(self):
        with tempfile.TemporaryDirectory() as directory, patch(
            "update.container_images", side_effect=[{"old"}, set()]
        ), patch("update.docker", return_value=""), patch("update.prune_images") as prune:
            with self.assertRaises(RuntimeError):
                update(Path(directory) / "state.json")
            prune.assert_not_called()
