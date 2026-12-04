"""Regression checks for CI's independent race-suite time budgets.

Uses only the standard library so it can run before dependency installation.
"""
import re
import unittest
from pathlib import Path


WORKFLOW = (Path(__file__).resolve().parents[1] / ".github/workflows/ci.yml").read_text()


def job(name):
    match = re.search(
        rf"^  {re.escape(name)}:\n(.*?)(?=^  [a-z][a-z-]*:\n|\Z)",
        WORKFLOW,
        re.MULTILINE | re.DOTALL,
    )
    return match.group(1) if match else ""


class CITimeBudgetTests(unittest.TestCase):
    def test_tray_race_suite_has_its_own_runner_budget(self):
        # macOS's base suite took 20m, then the repeated web suite exceeded
        # the remaining 10m. Both suites must keep running, on separate jobs.
        self.assertNotIn("-tags", job("test"))
        tray = job("test-tray")
        self.assertTrue(tray, "tray race suite needs an independent job")
        for platform in ("ubuntu-latest", "macos-15", "windows-latest"):
            self.assertIn(platform, tray)
        self.assertIn("fail-fast: false", tray)
        self.assertIn("timeout-minutes: 30", tray)
        self.assertIn("-timeout 15m", tray)
        self.assertIn("-race", tray)
        self.assertIn("-tags menubar", tray)
        for package in ("./internal/menubar", "./internal/web", "./cmd/onwatch"):
            self.assertIn(package, tray)
        self.assertIn("-framework UniformTypeIdentifiers", tray)

    def test_ci_gate_requires_tray_job(self):
        self.assertRegex(job("ci-ok"), r"needs: \[[^\]]*\btest-tray\b")


class CIFrontendJobTests(unittest.TestCase):
    def test_ci_gate_requires_frontend_job(self):
        self.assertRegex(job("ci-ok"), r"needs: \[[^\]]*\bfrontend\b")

    def test_frontend_job_installs_and_tests_the_dashboard_js(self):
        frontend = job("frontend")
        self.assertTrue(frontend, "frontend job needs to exist")
        # npm lifecycle scripts run as the developer with access to their
        # Keychain and API keys, so the install must never run them.
        self.assertIn("npm ci --ignore-scripts", frontend)
        self.assertIn("npm test", frontend)


if __name__ == "__main__":
    unittest.main()
