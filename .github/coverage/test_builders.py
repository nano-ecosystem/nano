"""Coverage profiles from different Go minor versions can disagree on blocks."""
from pathlib import Path
import re
import unittest


class BuilderTest(unittest.TestCase):
    def test_builder_matches_module_toolchain(self):
        root = Path(__file__).resolve().parents[2]
        version = re.search(r"^go (\d+\.\d+)\b", (root / "go.mod").read_text(), re.M)
        self.assertIsNotNone(version)
        for path in ("tests/e2e/docker/Dockerfile", "examples/cluster/Dockerfile",
                     "internal/cli/templates/cluster/Dockerfile.tmpl",
                     "internal/cli/templates/unified/Dockerfile.tmpl"):
            with self.subTest(path=path):
                builder = re.search(r"^FROM golang:(\d+\.\d+)\b", (root / path).read_text(), re.M)
                self.assertIsNotNone(builder)
                self.assertEqual(builder[1], version[1], "align builder and module Go versions")
