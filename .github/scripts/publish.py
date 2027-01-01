"""Move GHCR tags under the publish-image concurrency lock."""

import json
import os
import re
import subprocess


def run(*args):
    return subprocess.check_output(args, text=True).strip()


def require(condition, reason):
    if not condition:
        raise SystemExit(reason)


def revision(image):
    revisions = set()
    for arch in ("amd64", "arm64"):
        config = json.loads(run("crane", "config", "--platform", f"linux/{arch}", image))
        require((config["os"], config["architecture"]) == ("linux", arch), f"Missing linux/{arch}")
        revisions.add(config["config"]["Labels"]["org.opencontainers.image.revision"])
    require(len(revisions) == 1, "Platform revisions disagree")
    return revisions.pop()


def publish(env):
    event, sha, digest = env["GITHUB_EVENT_NAME"], env["GITHUB_SHA"], env["DIGEST"]
    require(env["GITHUB_REF"] == "refs/heads/main", "Only main can publish")
    require(event in ("push", "workflow_dispatch"), "Unexpected trigger")
    require(re.fullmatch(r"sha256:[0-9a-f]{64}", digest), "Expected an image index digest")
    repo = "ghcr.io/" + env["GITHUB_REPOSITORY"]
    history = run("git", "rev-list", "--first-parent", "FETCH_HEAD").splitlines()
    tags = set(run("crane", "ls", repo).splitlines())

    def resolve(tag):
        return run("crane", "digest", f"{repo}:{tag}")

    def tag(name, source):
        print(f"{repo}:{name} -> {source}", flush=True)
        run("crane", "tag", f"{repo}@{source}", name)
        require(resolve(name) == source, f"Could not verify {name}")

    commit = revision(f"{repo}@{digest}")
    require(commit in history, "Image is not from main")
    pin = f"sha-{commit}"
    if event == "push":
        require(commit == sha, "Build revision differs from push")
        # A rebuild can change provenance. Keep the first tested index for this commit.
        if pin in tags:
            digest = resolve(pin)
            require(revision(f"{repo}@{digest}") == commit, "Revision pin has changed")
        else:
            tag(pin, digest)
        short = f"sha-{commit[:7]}"
        if short not in tags:
            tag(short, digest)
        if "nightly" in tags:
            current = revision(f"{repo}@{resolve('nightly')}")
            if history.index(current) <= history.index(commit):
                print("Nightly already covers this revision")
                return
        tag("nightly", digest)
        return

    require(sha == history[0] and env["GITHUB_RUN_ATTEMPT"] == "1", "Dispatch a fresh run on main")
    version = env["VERSION"]
    previous = resolve("latest")
    if version == "initialize":
        require("stable" not in tags and previous == digest, "Only copy the current latest once")
        tag("stable", digest)
        return

    semver = r"(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}"
    require(re.fullmatch(semver, version), "Expected X.Y.Z")
    require(resolve(pin) == digest, "Digest does not match the tested main image")
    versions = [t for t in tags if re.fullmatch(semver, t)]
    require(version == max([version, *versions], key=lambda v: tuple(map(int, v.split(".")))),
            "Version would go backwards")
    require(version not in tags or resolve(version) == digest, "Version already in use")

    # A cancelled run may have written only one release alias. Only that
    # same version and digest can finish the interrupted promotion.
    stable = resolve("stable")
    if stable != previous:
        require(version in tags and digest in (stable, previous), "Stable and latest disagree")
        if previous == digest:
            previous = stable
    minor = version.rsplit(".", 1)[0]
    if previous == digest and version in tags:
        tag(minor, digest)
        return
    before = revision(f"{repo}@{previous}")
    nightly = revision(f"{repo}@{resolve('nightly')}")
    require(history.index(nightly) <= history.index(commit) < history.index(before),
            "Choose a published nightly newer than stable")

    old_minor = resolve(minor) if minor in tags else None
    tag(version, digest)
    try:
        tag("stable", digest)
        tag("latest", digest)
        tag(minor, digest)
    except (Exception, SystemExit):
        # Registries update aliases individually. Restore the previous release on failure.
        tag("stable", previous)
        tag("latest", previous)
        if old_minor:
            tag(minor, old_minor)
        raise


if __name__ == "__main__":
    publish(os.environ)
