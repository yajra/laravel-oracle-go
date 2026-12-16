"""Plan from Git history. Only the explicit publish subcommand can write to GitHub."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory


# For a vanity path, set (GitHub owner/repository, registered module root without /vN).
VANITY_MODULE = ("yajra/laravel-oracle-go", "go.yajrabox.com/oracle")


def output(*args):
    return subprocess.check_output(args, text=True).rstrip("\n")


def version(tag):
    number = r"(0|[1-9][0-9]*)"
    match = re.fullmatch(rf"v{number}\.{number}\.{number}", tag)
    return tuple(map(int, match.groups())) if match else None


def next_version(base, messages):
    major, minor, patch = base
    bump = None
    for message in messages:
        subject, _, body = message.partition("\n")
        header = re.fullmatch(r"([\w-]+)(?:\([^)]+\))?(!)?: .+", subject)
        if (header and header[2]) or re.search(r"^BREAKING[ -]CHANGE: .+", body, re.M):
            return (major + 1, 0, 0) if major else (0, minor + 1, 0)
        if header and header[1] == "feat":
            bump = (major, minor + 1, 0)
        elif header and header[1] in {"fix", "perf", "revert"} and bump is None:
            bump = (major, minor, patch + 1)
    return bump


def module_major(repo, module):
    root = f"github.com/{repo}"
    if VANITY_MODULE is not None:
        expected_repo, root = VANITY_MODULE
        if repo != expected_repo:
            raise SystemExit(f"Expected the {expected_repo} repository.")
    match = re.fullmatch(re.escape(root) + r"(?:/v([2-9]|[1-9][0-9]+))?", module)
    if not match:
        raise SystemExit(f"Expected a root module at {root} or {root}/vN (N >= 2).")
    return int(match[1]) if match[1] else None


def module_at(commit, repo):
    # Read historical go.mod without checking out or executing historical code.
    with TemporaryDirectory() as directory:
        manifest = Path(directory) / "go.mod"
        manifest.write_text(output("git", "show", f"{commit}:go.mod") + "\n")
        data = json.loads(output("go", "mod", "edit", "-json", str(manifest)))
    module = data["Module"]["Path"]
    major = module_major(repo, module)
    if any(not item["New"].get("Version") for item in data.get("Replace") or []):
        raise SystemExit("Review local replace directives before releasing this module.")
    return module, major


def plan(repo, tag="", sync=False):
    if tag and not version(tag):
        raise SystemExit("Use a stable vX.Y.Z tag.")
    tags = output("git", "tag", "--list").splitlines()
    head = output("git", "rev-parse", "HEAD")
    if sync and tag not in tags:
        raise SystemExit("Sync requires one existing stable tag.")
    if not sync and tag in tags:
        raise SystemExit("That tag already exists. Review it before using sync_only.")
    commit = output("git", "rev-parse", f"refs/tags/{tag}^{{commit}}") if sync else head
    module, major = module_at(commit, repo)
    majors = {major} if major else {0, 1}
    versions = {v: t for t in tags if (v := version(t)) and v[0] in majors}
    base = max(versions, default=None)
    if sync or base:
        previous = commit if sync else f"refs/tags/{versions[base]}"
        subprocess.run(["git", "merge-base", "--is-ancestor", previous, head], check=True)
    if not tag:
        if not base:
            raise SystemExit("Supply the first stable tag for this module path.")
        messages = output("git", "log", "-z", "--format=%B", f"{previous}..{head}")
        bump = next_version(base, messages.split("\0"))
        if not bump:
            print("No releasable commits.", file=sys.stderr)
            return None
        tag = "v" + ".".join(map(str, bump))
    if version(tag)[0] not in majors:
        raise SystemExit(f"{tag} is incompatible with {module}. Review the module major suffix.")
    if not sync and base and version(tag) <= base:
        raise SystemExit(f"Choose a version above {versions[base]}.")
    return tag, commit, module


def items(repo, resource):
    pages = output("gh", "api", "--paginate", "--slurp", f"repos/{repo}/{resource}?per_page=100")
    return [item for page in json.loads(pages) for item in page]


def publish(repo, tag, commit, module, sync):
    module_major(repo, module)
    tags = {t["name"]: t["commit"]["sha"] for t in items(repo, "tags")}
    releases = {r["tag_name"]: r for r in items(repo, "releases")}
    if sync:
        if tags.get(tag) != commit:
            raise SystemExit(f"{tag} is missing or has moved. Refusing to recreate it.")
        if tag in releases:
            if releases[tag]["draft"] or releases[tag]["prerelease"]:
                raise SystemExit(f"Review the existing draft or prerelease for {tag}.")
            print(f"{tag} already has a published release.")
            return
    else:
        if tag in tags or tag in releases:
            raise SystemExit(f"{tag} already exists. Review before syncing.")
        if output("gh", "api", f"repos/{repo}/commits/main", "--jq", ".sha") != commit:
            raise SystemExit("main changed during checks. Run a fresh plan.")
        # The create-ref endpoint cannot overwrite an existing tag.
        output("gh", "api", f"repos/{repo}/git/refs", "-f", f"ref=refs/tags/{tag}", "-f", f"sha={commit}")

    command = [
        "gh", "release", "create", tag, "--repo", repo, "--verify-tag",
        "--title", tag, "--generate-notes", "--notes", f"Install with `go get {module}@{tag}`.",
    ]
    if any(v > version(tag) for t in tags if (v := version(t))):
        command.append("--latest=false")
    subprocess.run(command, check=True)


if __name__ == "__main__":
    repo = os.environ["GITHUB_REPOSITORY"]
    sync = os.environ.get("SYNC_ONLY") == "true"
    if sys.argv[1:] == ["plan"]:
        result = plan(repo, os.environ.get("REQUESTED_TAG", ""), sync)
        if result:
            for key, value in zip(("tag", "commit", "module"), result):
                print(f"{key}={value}")
    elif sys.argv[1:] == ["publish"]:
        publish(repo, os.environ["TAG"], os.environ["COMMIT"], os.environ["MODULE"], sync)
    else:
        raise SystemExit("Usage: release.py plan | publish")
