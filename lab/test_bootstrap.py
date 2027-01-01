import io
import json
import unittest
import urllib.error
from contextlib import redirect_stderr, redirect_stdout
from unittest.mock import patch

from lab.scripts import bootstrap, bootstrap_full


def response(body):
    return io.BytesIO(json.dumps(body).encode())


def failure(status):
    return urllib.error.HTTPError("http://lab", status, "unavailable", {}, io.BytesIO(b"error"))


class BootstrapTest(unittest.TestCase):
    def setUp(self):
        self.stdout = self.enterContext(redirect_stdout(io.StringIO()))
        self.stderr = self.enterContext(redirect_stderr(io.StringIO()))
        self.enterContext(patch("time.sleep"))

    def test_sync_wait_stops_when_the_submitted_command_completes(self):
        states = [response({"status": s}) for s in ("queued", "started", "completed")]
        with patch("urllib.request.urlopen", side_effect=states) as request, patch("time.sleep") as sleep:
            bootstrap.wait_for_sync(42)
        self.assertEqual([args[0].selector for args, _ in request.call_args_list], ["/api/v1/command/42"] * 3)
        self.assertEqual(sleep.call_count, 2)

    def test_transient_sync_poll_failures_do_not_end_the_wait(self):
        states = [ConnectionResetError(), failure(503), response({"status": "started"}), response({"status": "completed"})]
        with patch("urllib.request.urlopen", side_effect=states) as request:
            bootstrap.wait_for_sync(42)
        self.assertEqual(request.call_count, 4)

    def test_sync_already_complete_or_still_running_at_deadline(self):
        for status in ("completed", "started"):
            with patch("urllib.request.urlopen", return_value=response({"status": status})), \
                    patch("time.monotonic", side_effect=[0, 0, 5, 5]), patch("time.sleep") as sleep:
                bootstrap.wait_for_sync(1)
                if status == "completed":
                    sleep.assert_not_called()
                else:
                    sleep.assert_called_once_with(0)

    def test_failed_write_stops_before_success_marker(self):
        schema = [{"implementation": "Torznab", "fields": []}]
        with patch("urllib.request.urlopen", side_effect=[response([]), response(schema), failure(403)]):
            with self.assertRaises(urllib.error.HTTPError):
                bootstrap.prowlarr()
        self.assertNotIn("  +", self.stdout.getvalue())
        self.assertIn("403", self.stderr.getvalue())

    def test_empty_success_and_optional_lookup(self):
        with patch("urllib.request.urlopen", side_effect=[io.BytesIO(), failure(503)]):
            bootstrap.call(bootstrap.SONARR, "POST", "/rootfolder", {})
            self.assertIsNone(bootstrap.call(bootstrap.SONARR, "GET", "/series/lookup", optional=True))

    def test_full_setup_only_prints_assignments_after_login_retry(self):
        logins = []

        def serve(req, *args, **kwargs):
            if req.selector.endswith("/auth/jellyfin"):
                logins.append(json.loads(req.data))
                if "serverType" in logins[-1]:
                    raise failure(400)
            if req.selector.endswith("/settings/main"):
                return response({"apiKey": "sk"})
            return response({"ok": True})

        self.enterContext(patch("urllib.request.urlopen", return_value=response({"mediaServerType": 4})))
        with patch.object(bootstrap_full, "jellyfin", return_value="jk"), patch("urllib.request.OpenerDirector.open", side_effect=serve):
            bootstrap_full.main()
        self.assertEqual([body.get("serverType") for body in logins], [2, None])
        self.assertEqual(self.stdout.getvalue().splitlines(), [
            "JELLYFIN_URL=http://jellyfin:8096", "JELLYFIN_API_KEY=jk",
            "SEERR_URL=http://seerr:5055", "SEERR_API_KEY=sk",
        ])
        self.assertIn("400", self.stderr.getvalue())

    def test_missing_key_emits_nothing(self):
        for jk, sk in ((None, "sk"), ("jk", None)):
            with patch.object(bootstrap_full, "jellyfin", return_value=jk), patch.object(bootstrap_full, "seerr", return_value=sk):
                with self.assertRaisesRegex(SystemExit, "API key"):
                    bootstrap_full.main()
            self.assertEqual(self.stdout.getvalue(), "")

    def test_jellyfin_waits_for_healthy_before_setup(self):
        starting = urllib.error.URLError("starting")
        replies = [starting, failure(503), io.BytesIO(b"Degraded"), io.BytesIO(b"Healthy")]
        configured = [
            {"StartupWizardCompleted": True}, {"AccessToken": "session"},
            [{"Name": "Shows"}, {"Name": "Movies"}], {"Items": [{"AppName": "roarr", "AccessToken": "jk"}]},
        ]
        with patch("urllib.request.urlopen", side_effect=replies) as health, patch.object(bootstrap_full, "req", side_effect=configured):
            self.assertEqual(bootstrap_full.jellyfin(), "jk")
        self.assertEqual([args[0] for args, _ in health.call_args_list], [bootstrap_full.JF + "/health"] * 4)
        with patch("urllib.request.urlopen", side_effect=starting):
            with self.assertRaisesRegex(SystemExit, "never came up"):
                bootstrap_full.jellyfin()

    def test_configured_login_omits_host_and_failed_settings_emit_nothing(self):
        logins = []

        def serve(req, *args, **kwargs):
            if req.selector.endswith("/auth/jellyfin"):
                logins.append(json.loads(req.data))
            if req.selector.endswith("/settings/main"):
                raise failure(500)
            return response({"ok": True})

        self.enterContext(patch("urllib.request.urlopen", return_value=response({"mediaServerType": 2})))
        with patch.object(bootstrap_full, "jellyfin", return_value="jk"), patch("urllib.request.OpenerDirector.open", side_effect=serve):
            with self.assertRaises(urllib.error.HTTPError):
                bootstrap_full.main()
        self.assertEqual(logins, [{"username": "admin", "password": "adminadmin"}])
        self.assertEqual(self.stdout.getvalue(), "")
        self.assertIn("500", self.stderr.getvalue())
