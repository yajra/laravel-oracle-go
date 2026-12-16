"""Offline tests using disposable Git history and simulated GitHub responses."""

import os
import subprocess
import unittest
from contextlib import chdir
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

import release


REPO, MODULE = release.VANITY_MODULE or ("example/rowindex", "github.com/example/rowindex")
ACL = ("yajra/laravel-acl-go", "go.yajrabox.com/acl")
SHA = "a" * 40


class PlanTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(chdir(self.enterContext(TemporaryDirectory())))
        self.enterContext(patch.dict(os.environ, {
            "GOWORK": "off", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1",
        }))
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "test@example.invalid")
        self.write_module(MODULE)
        self.first = self.git("rev-parse", "HEAD")

    def git(self, *args):
        return release.output("git", *args)

    def write_module(self, path, extra=""):
        Path("go.mod").write_text(f"module {path}\n\ngo 1.23\n{extra}")
        self.git("add", "go.mod")
        self.git("commit", "-qm", "chore: set module path")

    def test_first_tag_is_explicit_and_valid(self):
        for tag in ("", "0.1.0", "v01.0.0", "v1.0.0-rc.1", "v2.0.0", "v0.1.0\nx=y"):
            with self.subTest(tag=tag), self.assertRaises(SystemExit):
                release.plan(REPO, tag)
        self.assertEqual(release.plan(REPO, "v0.1.0"), ("v0.1.0", self.first, MODULE))
        self.assertEqual(self.git("tag"), "")

    def test_conventional_commits_from_highest_stable_tag(self):
        for tag in ("v0.9.0", "v0.11.0", "v0.12.0-rc.1"):
            self.git("tag", tag)
        self.git("commit", "--allow-empty", "-qm", "docs: explain registration")
        self.assertIsNone(release.plan(REPO))
        self.git("commit", "--allow-empty", "-qm", "fix(db): count rows")
        self.assertEqual(release.plan(REPO)[0], "v0.11.1")
        self.git("commit", "--allow-empty", "-qm", "feat: support models")
        self.assertEqual(release.plan(REPO), ("v0.12.0", self.git("rev-parse", "HEAD"), MODULE))
        for tag in ("v0.10.1", "v0.11.0"):
            with self.assertRaises(SystemExit):
                release.plan(REPO, tag)

    def test_breaking_changes_require_the_right_module_path(self):
        self.git("tag", "v0.1.0")
        self.git("commit", "--allow-empty", "-qm", "feat!: change the table API")
        self.assertEqual(release.plan(REPO)[0], "v0.2.0")
        self.git("tag", "v1.0.0")
        self.git("commit", "--allow-empty", "-qm", "refactor: use services\n\nBREAKING CHANGE: remove facade")
        with self.assertRaisesRegex(SystemExit, "major suffix"):
            release.plan(REPO)
        self.write_module(MODULE + "/v2")
        self.assertEqual(release.plan(REPO, "v2.0.0")[2], MODULE + "/v2")
        self.git("tag", "v2.0.0")
        self.git("commit", "--allow-empty", "-qm", "perf: stream rows")
        self.assertEqual(release.plan(REPO)[0], "v2.0.1")

    def test_sync_uses_the_tagged_manifest_and_peeled_commit(self):
        self.git("tag", "-a", "v1.0.0", "-m", "First release")
        self.write_module(MODULE + "/v2")
        self.assertEqual(release.plan(REPO, "v1.0.0", True), ("v1.0.0", self.first, MODULE))
        for tag in ("", "v1.0.1"):
            with self.assertRaises(SystemExit):
                release.plan(REPO, tag, True)

    @patch("release.VANITY_MODULE", ACL)
    def test_vanity_module_is_bound_to_one_repository(self):
        repo, root = ACL
        self.write_module(root + "/v2")
        self.assertEqual(release.plan(repo, "v2.0.0")[2], root + "/v2")
        with self.assertRaisesRegex(SystemExit, "repository"):
            release.plan("example/fork", "v2.0.0")
        for path in (f"github.com/{repo}", "go.yajrabox.com/datatables", root + "/migrations"):
            self.write_module(path)
            with self.subTest(path=path), self.assertRaisesRegex(SystemExit, "Expected a root module"):
                release.plan(repo, "v0.1.0")

    def test_rejects_unrelated_history(self):
        self.git("switch", "-qc", "unrelated")
        self.git("commit", "--allow-empty", "-qm", "fix: branch only")
        self.git("tag", "v0.5.0")
        self.git("switch", "-q", "main")
        with self.assertRaises(subprocess.CalledProcessError):
            release.plan(REPO, "v0.5.0", True)

    def test_rejects_wrong_destination_and_local_replacements(self):
        with self.assertRaises(SystemExit):
            release.plan("example/other", "v0.1.0")
        self.write_module(MODULE, "replace example.com/lib => ../lib\n")
        with self.assertRaisesRegex(SystemExit, "local replace"):
            release.plan(REPO, "v0.1.0")


class PublishTests(unittest.TestCase):
    def setUp(self):
        self.remote = {"tags": [], "releases": []}
        self.enterContext(patch("release.items", side_effect=lambda repo, key: self.remote[key]))
        self.api = self.enterContext(patch("release.output", return_value=SHA))
        self.run = self.enterContext(patch("release.subprocess.run"))

    def add_tag(self, tag="v0.1.0", sha=SHA):
        self.remote["tags"].append({"name": tag, "commit": {"sha": sha}})

    def publish(self, sync=False):
        release.publish(REPO, "v0.1.0", SHA, MODULE, sync)

    def test_create_ref_at_checked_commit_then_require_it_for_release(self):
        self.publish()
        self.api.assert_called_with(
            "gh", "api", f"repos/{REPO}/git/refs", "-f", "ref=refs/tags/v0.1.0", "-f", f"sha={SHA}",
        )
        self.assertIn("--verify-tag", self.run.call_args.args[0])
        self.assertNotIn("--latest=false", self.run.call_args.args[0])

    @patch("release.VANITY_MODULE", ACL)
    def test_vanity_release_targets_github_and_installs_from_the_module_path(self):
        repo, root = ACL
        with self.assertRaises(SystemExit):
            release.publish(repo, "v0.1.0", SHA, f"github.com/{repo}", False)
        self.api.assert_not_called()
        self.run.assert_not_called()
        release.publish(repo, "v0.1.0", SHA, root, False)
        command = self.run.call_args.args[0]
        self.assertEqual(command[command.index("--repo") + 1], repo)
        self.assertEqual(command[command.index("--notes") + 1], f"Install with `go get {root}@v0.1.0`.")

    def test_new_tag_requires_current_main_and_unused_tag(self):
        self.api.return_value = "b" * 40
        with self.assertRaises(SystemExit):
            self.publish()
        self.api.assert_called_once()
        self.add_tag()
        with self.assertRaises(SystemExit):
            self.publish()
        self.api.assert_called_once()
        self.run.assert_not_called()

    def test_sync_preserves_newer_release_without_creating_a_tag(self):
        self.add_tag()
        self.add_tag("v1.0.0")
        self.publish(sync=True)
        self.api.assert_not_called()
        self.assertIn("--latest=false", self.run.call_args.args[0])
        self.assertIn("--verify-tag", self.run.call_args.args[0])

    def test_sync_requires_matching_remote_tag(self):
        with self.assertRaises(SystemExit):
            self.publish(sync=True)
        self.add_tag(sha="b" * 40)
        with self.assertRaises(SystemExit):
            self.publish(sync=True)
        self.api.assert_not_called()
        self.run.assert_not_called()

    def test_sync_preserves_existing_releases(self):
        self.add_tag()
        item = {"tag_name": "v0.1.0", "draft": False, "prerelease": False}
        self.remote["releases"] = [item]
        self.publish(sync=True)
        for field in ("draft", "prerelease"):
            self.remote["releases"] = [{**item, field: True}]
            with self.assertRaises(SystemExit):
                self.publish(sync=True)
        self.api.assert_not_called()
        self.run.assert_not_called()


if __name__ == "__main__":
    unittest.main()
