"""Validate the offline GraphX entity-resolution dataset."""

import json
import re
import sys
from collections import Counter
from pathlib import Path

from jsonschema import Draft202012Validator

ROOT = Path(__file__).resolve().parent
LABELS = {"positive", "negative", "ambiguous"}
SYNTHETIC_STRONG_NAMESPACES = {"syn-person-id": "person", "syn-org-reg": "organization"}


def unique(values, description):
    result = set()
    for value in values:
        if value in result:
            raise ValueError(f"Duplicate {description}: {value}")
        result.add(value)
    return result


def matcher_fields(record):
    fields = {
        key: value
        for key, value in record.items()
        if key not in {"id", "origin", "locator"}
    }
    if "identifiers" in fields:
        fields["identifiers"] = sorted(
            fields["identifiers"], key=lambda item: (item["namespace"], item["value"])
        )
    return json.dumps(fields, sort_keys=True)


def validate_pair(query, pair):
    candidate = pair["record"]
    candidate_id = candidate["id"]
    if query["type"] != candidate["type"] and pair["label"] != "negative":
        raise ValueError(
            f"{candidate_id}: entity type conflict requires a negative label"
        )
    if pair["forbid_auto_link"]:
        return

    query_ids = {
        item["namespace"]: item["value"] for item in query.get("identifiers", [])
    }
    candidate_ids = {
        item["namespace"]: item["value"] for item in candidate.get("identifiers", [])
    }
    shared_namespaces = (
        query_ids.keys() & candidate_ids.keys() & SYNTHETIC_STRONG_NAMESPACES.keys()
    )
    if any(
        query_ids[namespace] != candidate_ids[namespace]
        for namespace in shared_namespaces
    ):
        raise ValueError(f"{candidate_id}: identifier conflict forbids auto-link")

    query_dob, candidate_dob = (
        query.get("date_of_birth"),
        candidate.get("date_of_birth"),
    )
    if query_dob and candidate_dob and query_dob != candidate_dob:
        raise ValueError(f"{candidate_id}: date of birth conflict forbids auto-link")

    date_field = "date_of_birth" if query["type"] == "person" else "registration_date"
    matching_date = date_field in query and query[date_field] == candidate.get(
        date_field
    )
    if not shared_namespaces and not matching_date:
        raise ValueError(
            f"{candidate_id}: insufficient comparable attributes for auto-link"
        )


def validate_split(data, split, version):
    if data["split"] != split or data["dataset_version"] != version:
        raise ValueError(f"{split}: split or dataset_version disagrees with filename")

    scenarios = data["scenarios"]
    scenario_ids = unique((case["id"] for case in scenarios), "scenario ID")
    record_ids = set()
    origin_ids = set()
    identifiers = set()
    located_records = {}
    labels = Counter()
    for case in scenarios:
        query = case["query"]
        pairs = case["candidates"]
        records = [query, *(pair["record"] for pair in pairs)]
        case_locators = set()
        for record in records:
            record_id = record["id"]
            if record_id in record_ids:
                raise ValueError(f"Duplicate record ID: {record_id}")
            record_ids.add(record_id)
            origin_id = record["origin"]
            origin = data["origins"].get(origin_id)
            if origin is None:
                raise ValueError(f"{record_id}: unknown origin reference")
            origin_ids.add(origin_id)
            location = (origin["source"], origin["revision"], record["locator"])
            if location in case_locators:
                raise ValueError(f"{record_id}: duplicate source record in scenario")
            case_locators.add(location)
            fields = matcher_fields(record)
            previous_fields, previous_family = located_records.setdefault(
                location, (fields, case["family"])
            )
            if previous_fields != fields:
                raise ValueError(
                    f"{record_id}: inconsistent attributes for source record"
                )
            if previous_family != case["family"]:
                raise ValueError(
                    f"{record_id}: repeated source record has a different family"
                )
            record_identifiers = record.get("identifiers", [])
            unique(
                (item["namespace"] for item in record_identifiers),
                f"identifier namespace in {record_id}",
            )
            for item in record_identifiers:
                namespace = item["namespace"]
                record_type = record["type"]
                if (
                    SYNTHETIC_STRONG_NAMESPACES.get(namespace, record_type)
                    != record_type
                ):
                    raise ValueError(
                        f"{record_id}: identifier namespace conflicts with entity type"
                    )
                identifiers.add((namespace, item["value"]))
        for pair in pairs:
            validate_pair(query, pair)
        case_labels = Counter(pair["label"] for pair in pairs)
        if case_labels["positive"] > 1:
            raise ValueError(f"{case['id']}: multiple confirmed target entities")
        labels.update(case_labels)

    if record_ids & scenario_ids:
        raise ValueError(f"{split}: record and scenario IDs must be distinct")
    if labels.keys() != LABELS:
        raise ValueError(f"{split}: all three labels are required")
    if origin_ids != data["origins"].keys():
        raise ValueError(f"{split}: unused origin entries")

    keys = {
        "ID": scenario_ids | record_ids,
        "family": {case["family"] for case in scenarios},
        "origin locator": located_records.keys(),
        "matcher input": {fields for fields, _ in located_records.values()},
        "identifier": identifiers,
    }
    return len(scenarios), labels, keys


def read_json(path):
    def unique_object(pairs):
        unique((key for key, _ in pairs), "JSON key")
        return dict(pairs)

    return json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique_object)


def main(version):
    if not re.fullmatch(r"v[1-9][0-9]*", version):
        raise ValueError("Dataset version must be v followed by a positive integer")
    schema = read_json(ROOT / "annotations.v1.schema.json")
    Draft202012Validator.check_schema(schema)
    validator = Draft202012Validator(
        schema, format_checker=Draft202012Validator.FORMAT_CHECKER
    )

    results = {}
    for split in ("dev", "holdout"):
        data = read_json(ROOT / f"{split}.{version}.json")
        if error := next(validator.iter_errors(data), None):
            raise ValueError(f"{split}: invalid {error.json_path} ({error.validator})")
        results[split] = validate_split(data, split, version)

    for name, dev_values in results["dev"][2].items():
        if overlap := dev_values & results["holdout"][2][name]:
            raise ValueError(f"Dev/holdout {name} overlap: {len(overlap)} shared keys")

    for split, (count, labels, _) in results.items():
        print(f"{split}: {count} scenarios, {dict(sorted(labels.items()))}")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("Usage: validate.py <dataset_version>")
    main(sys.argv[1])
