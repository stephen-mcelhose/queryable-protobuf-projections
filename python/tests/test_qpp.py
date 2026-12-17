import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "python" / "qpp"))

import aip160
import decoder
import descriptor_validator
import encoder
import query_ast
from plugins.prefix_pair import register_default_codecs


class TestQPPPythonRuntime(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        register_default_codecs()
        cls.plan = descriptor_validator.validate_and_compile(
            ROOT / "examples" / "telemetry" / "telemetry.pb",
            ROOT / "examples" / "telemetry" / "manifest.json",
        )
        cls.records = [
            {
                "eventId": "00a981f3-c647-43b9-a356-490d1d5ce7cc",
                "batchGroup": "RUN-2026-W10",
                "groupInstance": "G1005-I3",
                "groupClass": "G1005",
                "entity": {"source": "RACK", "id": "S-0042"},
                "recordedAt": "2026-03-05T12:00:00Z",
                "annotations": {"env": "prod", "tier": "gold"},
                "readings": [
                    {"metricCode": "TEMP_C", "numeric": {"value": 84.5}},
                    {"metricCode": "STATUS", "categorical": {"label": "CRIT"}},
                    {"metricCode": "OPS_NOTE", "text": {"note": "Thermal spike detected"}},
                ],
            },
            {
                "eventId": "85907058-7d2c-48c1-be92-bd35cd228313",
                "batchGroup": "RUN-2026-W11",
                "groupInstance": "G1008-I1",
                "groupClass": "G1008",
                "entity": {"source": "EDGE", "id": "S-0099"},
                "recordedAt": "2026-03-06T12:00:00Z",
                "deleted": {"userId": "ops"},
                "annotations": {"env": "staging"},
                "readings": [
                    {"metricCode": "TEMP_C", "numeric": {"value": 22.0}},
                    {"metricCode": "STATUS", "categorical": {"label": "OK"}},
                ],
            },
        ]
        blob, _ = encoder.encode_records(cls.plan, cls.records)
        cls.ds = decoder.decode_blob(blob)

    def test_aip160_compound_query(self) -> None:
        expr = aip160.compile_aip160(
            self.ds,
            'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"',
        )
        rows, _ = query_ast.eval_expr(self.ds, expr)
        self.assertEqual(rows.tolist(), [0])

    def test_fail_closed_on_ignored_field(self) -> None:
        with self.assertRaises(KeyError):
            aip160.compile_aip160(self.ds, 'locale = "en-US"')


if __name__ == "__main__":
    unittest.main()
