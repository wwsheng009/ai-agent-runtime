import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

import parked_turn_probe as probe


class ProbeTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.paths = []
        for name, schema in [
            ('runtime', """CREATE TABLE session_runtime_state(session_id,status,current_turn_id,
                current_episode_id,finalized_turn_id,finalized_episode_id,turn_phase);
                INSERT INTO session_runtime_state VALUES ('fixture','running','t','e',NULL,NULL,'running');"""),
            ('history', """CREATE TABLE session_messages(session_id,turn_id,seq);
                INSERT INTO session_messages VALUES ('fixture','t',1), ('fixture','t',3);"""),
            ('leases', 'CREATE TABLE session_actor_leases(session_id,owner_id,expires_at);')]:
            path = self.root / (name + ' #.sqlite')
            self.create(path, 'fixture', 't', schema)
            self.paths.append(path)

    def create(self, path, session, turn, schema):
        # Only create new files in the private test directory. Never open an
        # existing DB (including symlink/hardlink aliases) for writing.
        if (path.resolve().parent != self.root or '.aicli' in str(self.root).lower()
                or (session, turn) != ('fixture', 't')):
            raise ValueError('not an isolated fixture')
        path.touch(exist_ok=False)
        with closing(sqlite3.connect(path)) as db:
            db.executescript(schema)

    def test_boundaries(self):
        for path, session, turn in [(self.root.parent/'x', 'fixture', 't'),
                                    (self.root/'x', 'live', 't'), (self.root/'x', 'fixture', 'live')]:
            with self.assertRaises(ValueError):
                self.create(path, session, turn, '')
        with self.assertRaises(FileExistsError):
            self.create(self.paths[0], 'fixture', 't', '')
        for path in self.paths:
            with probe.reader(path) as db:
                self.assertEqual(db.execute('PRAGMA query_only').fetchone()[0], 1)
                db.execute('PRAGMA query_only=0')  # URI is a separate barrier
                with self.assertRaises(sqlite3.OperationalError):
                    db.execute('CREATE TABLE forbidden(x)')

    def test_independent_observations(self):
        before = [p.read_bytes() for p in self.paths]
        report = probe.inspect(*self.paths, 'fixture', 't', 'e')
        self.assertEqual(report['runtime']['turn_phase'], 'running')
        self.assertEqual(report['history']['code'], 'canonical_sequence_gap')
        self.assertEqual(report['lease']['code'], 'empty_result')
        self.assertEqual(probe.inspect(*self.paths, 'missing', 't', 'e')['runtime']['code'], 'session_not_found')
        self.assertEqual(probe.inspect(*self.paths, 'fixture', 't', 'wrong')['runtime']['code'], 'identity_conflict')
        self.assertEqual(probe.inspect(*self.paths, 'fixture', 'other', 'e')['runtime']['code'], 'identity_conflict')
        self.assertEqual([p.read_bytes() for p in self.paths], before)
        missing = self.root / 'absent'
        report = probe.inspect(missing, missing, self.paths[2], 'fixture', 't', 'e')
        self.assertEqual(report['runtime']['code'], 'runtime_state_unavailable')
        self.assertEqual(report['history']['code'], 'canonical_history_unavailable')
        self.assertFalse(missing.exists())

    def test_finalized_identity_is_accepted(self):
        finalized = self.root / 'finalized.sqlite'
        self.create(finalized, 'fixture', 't', """CREATE TABLE session_runtime_state(session_id,status,
            current_turn_id,current_episode_id,finalized_turn_id,finalized_episode_id,turn_phase);
            INSERT INTO session_runtime_state VALUES ('fixture','idle',NULL,NULL,'t','e','finalized');""")
        report = probe.inspect(finalized, self.paths[1], self.paths[2], 'fixture', 't', 'e')
        self.assertEqual(report['runtime']['code'], 'ok')
        self.assertEqual(report['runtime']['turn_phase'], 'finalized')

    def test_schema_and_duplicate_sequence_are_classified(self):
        missing_schema = self.root / 'missing-schema.sqlite'
        missing_schema.touch(exist_ok=False)
        duplicate = self.root / 'duplicate.sqlite'
        self.create(duplicate, 'fixture', 't', """CREATE TABLE session_messages(session_id,turn_id,seq);
            INSERT INTO session_messages VALUES ('fixture','t',1), ('fixture','t',1);""")

        report = probe.inspect(self.paths[0], missing_schema, self.paths[2], 'fixture', 't', 'e')
        self.assertEqual(report['history']['code'], 'canonical_history_unavailable')

        report = probe.inspect(self.paths[0], duplicate, self.paths[2], 'fixture', 't', 'e')
        self.assertEqual(report['history']['code'], 'canonical_duplicate_sequence')


if __name__ == '__main__':
    unittest.main()
