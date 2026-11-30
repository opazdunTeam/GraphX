"""Regression tests for the offline annotation validator."""

import json
import tempfile
import unittest
from copy import deepcopy
from pathlib import Path
from unittest.mock import patch

import validate
from jsonschema import Draft202012Validator


class AnnotationValidationTest(unittest.TestCase):
    def setUp(self):
        self.dev = validate.read_json(validate.ROOT / "dev.v1.json")
        self.holdout = validate.read_json(validate.ROOT / "holdout.v1.json")
        self.schema = validate.read_json(validate.ROOT / "annotations.v1.schema.json")
        self.validator = Draft202012Validator(
            self.schema, format_checker=Draft202012Validator.FORMAT_CHECKER
        )

    def test_rejects_auto_link_for_weak_or_conflicting_positive_pairs(self):
        cases = self.dev["scenarios"]
        cases[4]["candidates"][1]["forbid_auto_link"] = False
        cases[0]["candidates"][1]["record"]["date_of_birth"] = "1984-03-15"
        cases[1]["candidates"][0]["record"]["identifiers"][0]["value"] = "GX-D-002"

        for case, index, error in (
            (cases[4], 1, "insufficient comparable attributes"),
            (cases[0], 1, "date of birth conflict"),
            (cases[1], 0, "identifier conflict"),
        ):
            with (
                self.subTest(case=case["id"]),
                self.assertRaisesRegex(ValueError, error),
            ):
                validate.validate_pair(case["query"], case["candidates"][index])

    def test_rejects_cross_type_positive_even_with_auto_link_forbidden(self):
        case = self.dev["scenarios"][6]
        pair = case["candidates"][0]
        pair["label"] = "positive"
        with self.assertRaisesRegex(ValueError, "entity type conflict"):
            validate.validate_split(self.dev, "dev", "v1")

    def test_rejects_duplicate_origin_locator_in_scenario(self):
        case = self.dev["scenarios"][0]
        case["candidates"][0]["record"]["locator"] = case["query"]["locator"]
        with self.assertRaisesRegex(ValueError, "duplicate source record"):
            validate.validate_split(self.dev, "dev", "v1")

    def test_requires_same_family_for_reused_source_record(self):
        case = deepcopy(self.dev["scenarios"][0])
        case["id"] = "dev-99"
        case["query"]["id"] = "dev-99-0"
        for index, pair in enumerate(case["candidates"], 1):
            pair["record"].update(id=f"dev-99-{index}", locator=f"dev-99/{index}")
        self.dev["scenarios"].append(case)
        validate.validate_split(self.dev, "dev", "v1")

        case["family"] = "new-family"
        with self.assertRaisesRegex(
            ValueError, "repeated source record has a different family"
        ):
            validate.validate_split(self.dev, "dev", "v1")

    def test_rejects_synthetic_namespace_for_another_entity_type(self):
        query = self.dev["scenarios"][0]["query"]
        query["identifiers"] = [{"namespace": "syn-org-reg", "value": "GX-D-001"}]
        with self.assertRaisesRegex(
            ValueError, "identifier namespace conflicts with entity type"
        ):
            validate.validate_split(self.dev, "dev", "v1")

    def test_rejects_copied_matcher_input_with_different_metadata(self):
        dev = self.dev["scenarios"][0]["query"]
        # Use a negative candidate so copying facts does not change a positive pair's gate.
        holdout = self.holdout["scenarios"][0]["candidates"][1]["record"]
        holdout.update(name=dev["name"], date_of_birth=dev["date_of_birth"])
        with tempfile.TemporaryDirectory() as directory:
            folder = Path(directory)
            for filename, data in (
                ("annotations.v1.schema.json", self.schema),
                ("dev.v1.json", self.dev),
                ("holdout.v1.json", self.holdout),
            ):
                (folder / filename).write_text(json.dumps(data), encoding="utf-8")
            with (
                patch.object(validate, "ROOT", folder),
                self.assertRaisesRegex(ValueError, "Dev/holdout matcher input overlap"),
            ):
                validate.main("v1")

    def test_rejects_invalid_record_values(self):
        query = self.dev["scenarios"][0]["query"]
        for key, value in (
            ("id", "dev-01-0\n"),
            ("name", "\x00"),
            ("name", "\ud800"),
            ("date_of_birth", "1984-02-30"),
        ):
            with self.subTest(key=key, value=value):
                original = query[key]
                query[key] = value
                self.assertFalse(self.validator.is_valid(self.dev))
                query[key] = original


if __name__ == "__main__":
    unittest.main()
