import tempfile
import unittest
from pathlib import Path

import gate


class GateTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def write(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("mode: atomic\n" + text)
        return path

    def test_exact_floor(self):
        self.assertTrue(gate.passes(17, 20))
        self.assertFalse(gate.passes(8499, 10000))  # Rounds to 85.0%
        self.assertFalse(gate.passes(0, 0))

    def test_union_preserves_uncovered_statements(self):
        a = "github.com/nano-ecosystem/nano/a.go:2.1,2.4 7 "
        b = "github.com/nano-ecosystem/nano/b.go:3.1,3.4 10 "
        c = "github.com/nano-ecosystem/nano/c.go:4.1,4.4 3 "
        unit = self.write("unit", a+"1\n"+b+"0\n"+c+"0\n"+a+"2\n")
        server = self.write("server", a+"3\n"+b+"1\n")
        self.assertEqual(gate.totals(gate.merge([unit, server])), (17, 20))
        self.assertEqual(gate.totals(gate.merge([unit])), (7, 20))

    def test_missing_empty_corrupt_and_conflicting_profiles(self):
        unit = self.write("unit", "github.com/nano-ecosystem/nano/a.go:2.1,2.4 7 3\n")
        with self.assertRaises(FileNotFoundError):
            gate.merge([unit, self.root / "missing"])
        for bad in ("", "not a block\n", "github.com/nano-ecosystem/nano/a.go:2.1,2.4 8 1\n",
                    "github.com/nano-ecosystem/nano/a.go:2.1,2.4 7 -1\n",
                    "github.com/nano-ecosystem/nano/a.go:2.1,2.4 7 0\n",
                    "github.com/nano-ecosystem/nano/extra.go:2.1,2.4 7 1\n"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                gate.merge([unit, self.write("other", bad)])
        with self.assertRaises(ValueError):
            gate.merge([unit, self.write("other", "mode: set\n")])

    def test_complete_workflow(self):
        profile = "github.com/nano-ecosystem/nano/a.go:2.1,2.4 17 1\n"
        for name in ("unit", "native", "cli"):
            self.write(name + ".out", profile)
        for suite in gate.SUITES:
            for role in ("client", "server"):
                self.write(f"{suite}-{role}.out", profile)
        prefix = "github.com/nano-ecosystem/nano/plugins/seed/mysql/store.go:1.1,1.2"
        self.write("seed-unit.out", prefix+" 5 0\n"+profile.replace("nano/a.go","nano/plugins/seed/etcd/a.go"))
        for engine in ("postgres", "mysql", "tidb", "etcd"):
            self.write("seed-"+engine+".out", prefix+" 5 1\n")
            self.write("seed-"+engine+"-cli.out", profile)
        with self.assertRaises(FileNotFoundError):
            gate.aggregate(self.root)
        self.write("transport.out", profile)
        with self.assertRaises(ValueError):
            gate.aggregate(self.root)
        source = profile.replace("nano/a.go", "nano/plugins/transport/quic/a.go")
        self.write("transport.out", source)
        with self.assertRaises(ValueError):
            gate.aggregate(self.root)
        self.write("transport.out", "".join(source.replace("/quic/", part) for part in
                   ("/", "/internal/accept/", "/kcp/", "/quic/")))
        self.assertEqual(gate.totals(gate.aggregate(self.root)), (107, 107))
        (self.root / "seed-tidb-cli.out").unlink()
        with self.assertRaises(FileNotFoundError):
            gate.aggregate(self.root)
        self.write("seed-tidb-cli.out", profile)
        (self.root / "seed-tidb.out").unlink()
        with self.assertRaises(FileNotFoundError):
            gate.aggregate(self.root)
        self.write("seed-tidb.out", profile)
        with self.assertRaises(ValueError):
            gate.aggregate(self.root)
        self.write("seed-tidb.out", prefix+" 5 1\n")
        self.write("seed-unit.out", prefix+" 5 1\n"+profile)
        with self.assertRaises(ValueError):
            gate.aggregate(self.root)
        self.write("seed-unit.out", prefix+" 5 1\n")
        (self.root / "cluster-chaos-server.out").unlink()
        with self.assertRaises(FileNotFoundError):
            gate.aggregate(self.root)

    def test_required_suites(self):
        with self.assertRaises(FileNotFoundError):
            gate.aggregate(self.root)
