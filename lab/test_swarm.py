import io
import json
import os
import subprocess
import tempfile
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import Mock, patch

from lab.swarm import experiment


class SwarmTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.pack = Path(tmp.name) / experiment.TORRENT.name
        self.pack.write_bytes(b"pack")
        self.index = self.pack.with_name("index.json")
        self.entry = {"file": self.pack.name, "hash": "f" * 40}
        self.download = {"hash": self.entry["hash"], "name": self.pack.stem, "save_path": experiment.SAVE_PATH}
        self.enterContext(patch.object(experiment, "TORRENT", self.pack))
        self.enterContext(patch("time.sleep"))

    def test_make_detects_a_stale_payload(self):
        payload = self.pack.parent / self.pack.stem
        payload.mkdir()
        root = Path(__file__).resolve().parents[1]
        check = ["make", "-q", f"PAYLOAD={payload}", str(payload)]
        self.assertEqual(subprocess.run(check, cwd=root).returncode, 0)
        os.utime(payload, (1, 1))
        self.assertEqual(subprocess.run(check, cwd=root).returncode, 1)

    def test_only_deletes_selected_pack(self):
        other = {"file": "Another.Movie.torrent", "hash": "a" * 40}
        self.index.write_text(json.dumps({"Another.Movie": other, self.pack.stem: self.entry}))
        q = Mock()
        files = [{"name": "episode", "progress": 1}]
        q.get.side_effect = [[self.download], files, files, [self.download]]
        experiment.run(q, *experiment.load_pack(), "default")
        deletes = [args[1] for args, _ in q.post.call_args_list if args[0].endswith("/delete")]
        self.assertEqual(deletes, [{"hashes": self.entry["hash"], "deleteFiles": "true"}] * 2)

    def test_bad_index_stops_before_setup(self):
        for entry in ({}, dict(self.entry, file="Other.torrent"), dict(self.entry, hash="all")):
            self.index.write_text(json.dumps({self.pack.stem: entry}))
            with self.subTest(entry=entry), patch.object(experiment, "QB") as qb, patch("sys.argv", ["experiment"]):
                with self.assertRaisesRegex(SystemExit, "index.json"):
                    experiment.main()
                qb.assert_not_called()

    def test_refuses_existing_download_elsewhere(self):
        q = Mock()
        for mismatch in ({"hash": "a" * 40}, {"name": "Another.Movie"}, {"save_path": "/data/downloads/other"}):
            q.get.return_value = [{**self.download, **mismatch}]
            with self.subTest(mismatch=mismatch), self.assertRaisesRegex(SystemExit, "Refusing"):
                experiment.run(q, b"pack", self.entry["hash"], "default")
        q.post.assert_not_called()
        q.add.assert_not_called()

    def test_login_retries_startup_but_not_denied_credentials(self):
        replies = [urllib.error.URLError("starting"), io.BytesIO(b"Ok."), io.BytesIO(b"Fails.")]
        with patch("urllib.request.OpenerDirector.open", side_effect=replies):
            experiment.QB("http://fake")
            with self.assertRaisesRegex(SystemExit, "refused"):
                experiment.QB("http://fake")

    def test_waits_for_all_seeders(self):
        seed = {"hash": self.entry["hash"], "name": self.pack.stem, "progress": 1}
        clients = [Mock() for _ in experiment.SEEDS]
        for q in clients:
            q.get.side_effect = [[], [], [dict(seed, state="checkingUP")], [dict(seed, state="stalledUP")]]
        with patch.object(experiment, "QB", side_effect=clients), patch("builtins.print"):
            experiment.setup_seeds(b"pack", self.entry["hash"])
        for q in clients:
            q.add.assert_called_once()
            self.assertEqual(q.get.call_count, 4)

    def test_never_ready_seed_and_downloader(self):
        q = Mock()
        q.get.return_value = []
        with patch.object(experiment, "QB", return_value=q), self.assertRaisesRegex(SystemExit, "never started seeding"):
            experiment.setup_seeds(b"pack", self.entry["hash"])
        with self.assertRaisesRegex(SystemExit, "never listed files"):
            experiment.run(q, b"pack", self.entry["hash"], "default")
        q.post.assert_not_called()

    def run_experiment(self, reps, strategy):
        self.index.write_text(json.dumps({self.pack.stem: self.entry}))
        output = self.pack.with_name("results.json")
        self.enterContext(patch.object(experiment, "RESULTS", output))
        self.enterContext(patch.object(experiment, "setup_seeds"))
        self.enterContext(patch("sys.argv", ["experiment", str(reps), strategy]))
        with patch("builtins.print"):
            experiment.main()
        return json.loads(output.read_text(), parse_constant=self.fail)

    def test_median_uses_both_trials(self):
        with patch.object(experiment, "QB"), patch.object(experiment, "run", side_effect=[[1, 4], [3, 8]]):
            export = self.run_experiment(2, "default")
        self.assertEqual(export["summary"]["default"], dict(e01=2, e02=6, mean_wait=4, all=6))

    def test_stall_exports_null_durations(self):
        self.enterContext(patch("time.time", side_effect=[0, 401]))
        q = self.enterContext(patch.object(experiment, "QB")).return_value
        files = [{"name": str(i), "progress": 0} for i in range(2)]
        q.get.side_effect = [[], files, files, [self.download]]
        export = self.run_experiment(1, "focus+seq")
        q.post.assert_called_with("/api/v2/torrents/delete", {"hashes": self.entry["hash"], "deleteFiles": "true"})
        self.assertEqual(export["results"]["focus+seq"], [[None, None]])
        self.assertEqual(export["summary"]["focus+seq"], dict(e01=None, e02=None, mean_wait=None, all=None))
