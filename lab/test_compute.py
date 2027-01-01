import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


@unittest.skipUnless(Path("/proc/pressure/cpu").exists() and shutil.which("flock"), "Linux with flock")
class ComputeTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.env = dict(os.environ, HOME=tmp.name, XDG_RUNTIME_DIR=tmp.name, ROARR_ADMITTED="",
                        PATH=tmp.name + os.pathsep + os.environ["PATH"])
        for name, command in {
            "nproc": "echo 16",
            "awk": 'exec /usr/bin/awk "$1" "$HOME/${2##*/}"',
            "sleep": "exit 0",
        }.items():
            path = self.root / name
            path.write_text("#!/bin/sh\n" + command + "\n")
            path.chmod(0o755)
        (self.root / "meminfo").write_text("MemAvailable: 8000000 kB\n")
        (self.root / "cpu").write_text("some avg10=0.10 avg60=0.20\n")

    def slots(self, mode):
        # Probe both locks from a fresh file description while the job runs.
        return subprocess.check_output([
            ROOT / "scripts/compute", mode, "sh", "-c",
            'for slot in first second; do flock -n "$HOME/.cache/roarr/$slot" true || echo "$slot"; done',
        ], env=self.env, text=True, timeout=30).split()

    def test_admission(self):
        self.assertEqual(self.slots("work"), ["first"])
        self.env.pop("XDG_RUNTIME_DIR")
        self.assertEqual(self.slots("bench"), ["first", "second"])
        (self.root / "meminfo").write_text("MemAvailable: 1000000 kB\n")
        self.assertEqual(self.slots("work"), ["first", "second"])
        (self.root / "meminfo").write_text("MemAvailable: 8000000 kB\n")
        (self.root / "cpu").write_text("some avg10=20.0 avg60=0.20\n")
        self.assertEqual(self.slots("work"), ["first", "second"])
        with self.assertRaises(subprocess.CalledProcessError):
            self.slots("bench")

    def test_nested_work_cannot_skip_benchmark_admission(self):
        gate = ROOT / "scripts/compute"
        result = subprocess.run([gate, "work", gate, "bench", "true"],
                                env=self.env, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 2)

    def test_make_shares_prerequisites_and_reserves_swarm(self):
        def plan(*goals):
            return subprocess.check_output(["make", "-n", "-j2", *goals], cwd=ROOT,
                                           env=self.env, text=True, timeout=10)

        self.assertEqual(plan("web", "build").count("node build.mjs"), 1)
        self.assertIn("scripts/compute bench", plan("swarm"))
