import json
import unittest
from unittest.mock import patch

import publish


def digest(letter):
    return "sha256:" + letter * 64


class PublishTest(unittest.TestCase):
    def setUp(self):
        self.tags = {"latest": digest("a")}
        self.env = dict(GITHUB_REPOSITORY="owner/image", GITHUB_REF="refs/heads/main",
                        GITHUB_EVENT_NAME="push", GITHUB_RUN_ATTEMPT="1", GITHUB_SHA="c" * 40,
                        DIGEST=digest("c"))
        self.run = self.enterContext(patch("publish.run", side_effect=self.registry))

    def registry(self, *args):
        match args:
            case "git", "rev-list", "--first-parent", "FETCH_HEAD":
                return "\n".join(c * 40 for c in "cba")
            case "crane", "ls", _:
                return "\n".join(self.tags)
            case "crane", "digest", image:
                return self.tags[image.split(":")[-1]]
            case "crane", "config", "--platform", platform, image:
                labels = {"org.opencontainers.image.revision": image[-1] * 40}
                return json.dumps(dict(os="linux", architecture=platform.split("/")[1],
                                       config={"Labels": labels}))
            case "crane", "tag", image, name:
                self.tags[name] = image.split("@")[1]
            case _:
                self.fail(args)

    def dispatch(self, version, source="b", **overrides):
        publish.publish({**self.env, "GITHUB_EVENT_NAME": "workflow_dispatch",
                         "VERSION": version, "DIGEST": digest(source), **overrides})

    def test_pushes_finish_out_of_order(self):
        publish.publish(self.env)
        publish.publish(dict(self.env, GITHUB_SHA="b" * 40, DIGEST=digest("b")))
        self.assertEqual(self.tags, {
            "latest": digest("a"), "nightly": digest("c"),
            "sha-" + "b" * 40: digest("b"), "sha-bbbbbbb": digest("b"),
            "sha-" + "c" * 40: digest("c"), "sha-ccccccc": digest("c"),
        })

    def test_pr_tag_and_wrong_revision_never_publish(self):
        for override in [dict(GITHUB_EVENT_NAME="pull_request"), dict(GITHUB_REF="refs/tags/v1.2.3"),
                         dict(DIGEST=digest("b")), dict(DIGEST="latest")]:
            with self.assertRaises(SystemExit):
                publish.publish({**self.env, **override})
        self.assertEqual(self.tags, {"latest": digest("a")})

    def test_initialize_only_once_from_latest(self):
        with self.assertRaises(SystemExit):
            self.dispatch("initialize")
        self.dispatch("initialize", "a")
        with self.assertRaises(SystemExit):
            self.dispatch("initialize", "a")
        self.assertEqual(self.tags, {"latest": digest("a"), "stable": digest("a")})

    def test_promote_selected_index_and_refuse_stale_releases(self):
        self.dispatch("initialize", "a")
        publish.publish(dict(self.env, GITHUB_SHA="b" * 40, DIGEST=digest("b")))
        publish.publish(self.env)
        for override in [dict(GITHUB_RUN_ATTEMPT="2"), dict(GITHUB_SHA="b" * 40)]:
            with self.assertRaises(SystemExit):
                self.dispatch("1.2.3", **override)
        self.dispatch("1.2.3")
        self.assertEqual(self.tags["nightly"], digest("c"))
        for name in ("stable", "latest", "1.2", "1.2.3"):
            self.assertEqual(self.tags[name], digest("b"))
        before = self.tags.copy()
        for version, source in [("1.2.4", "b"), ("1.2.3", "c"), ("1.1.9", "c"), ("latest", "c")]:
            with self.assertRaises(SystemExit):
                self.dispatch(version, source)
        self.assertEqual(self.tags, before)

    def test_interrupted_release_only_resumes_with_its_version_and_digest(self):
        self.dispatch("initialize", "a")
        publish.publish(self.env)
        self.tags.update({"1.2.3": digest("c"), "stable": digest("c")})
        with self.assertRaises(SystemExit):
            self.dispatch("1.2.4", "c")
        self.dispatch("1.2.3", "c")
        self.assertEqual(self.tags["latest"], digest("c"))
        del self.tags["1.2"]
        self.dispatch("1.2.3", "c")
        self.assertEqual(self.tags["1.2"], digest("c"))

    def test_failed_latest_write_restores_stable(self):
        self.dispatch("initialize", "a")
        publish.publish(self.env)

        def fail_latest(*args):
            if args[:2] == ("crane", "tag") and args[-1] == "latest" and args[-2].endswith(digest("c")):
                raise OSError("write failed")
            return self.registry(*args)

        self.run.side_effect = fail_latest
        with self.assertRaises(OSError):
            self.dispatch("1.2.3", "c")
        self.assertNotIn("1.2", self.tags)
        for name in ("stable", "latest"):
            self.assertEqual(self.tags[name], digest("a"))
