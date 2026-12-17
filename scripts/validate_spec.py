#!/usr/bin/env python3
"""Check the deliverable specification and fixtures. Never executes product code."""
from pathlib import Path
from importlib.metadata import version
import argparse
import csv
import hashlib
import json
import os
import re
import sys
from jsonschema import Draft202012Validator, FormatChecker

ROOT = Path(__file__).resolve().parents[1]
checks = []
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--report", type=Path, default=ROOT / "contracts/package-validation.json",
                    help="Write the detailed validation report to this path.")
args = parser.parse_args()


def check(condition, label, detail=None):
    item = {"check": label, "passed": bool(condition)}
    if detail and not condition:
        item["detail"] = detail
    checks.append(item)


def read_json(rel):
    return json.loads((ROOT / rel).read_text(encoding="utf-8"))


def walk(value):
    if isinstance(value, dict):
        yield value
        for child in value.values():
            yield from walk(child)
    elif isinstance(value, list):
        for child in value:
            yield from walk(child)


def refs_resolve(schema):
    for obj in walk(schema):
        ref = obj.get("$ref")
        if not ref:
            continue
        if not ref.startswith("#/"):
            return False
        target = schema
        try:
            for part in ref[2:].split("/"):
                target = target[part.replace("~1", "/").replace("~0", "~")]
        except (KeyError, TypeError):
            return False
    return True


required = [
    "README.md", "MASTER_PROMPT.md", "AGENTS.md", "CHANGELOG.md",
    "PACKAGE_VALIDATION.md", "docs/PRD.md", "docs/ARCHITECTURE.md",
    "docs/API_SPEC.md", "docs/MCP_SPEC.md", "docs/UI_DESIGN.md",
    "docs/DATA_MODEL.md", "docs/DOMAIN_CONTRACTS.md", "docs/SECURITY.md",
    "docs/LIFECYCLE.md", "docs/DEPLOYMENT.md", "docs/ROADMAP.md",
    "docs/ACCEPTANCE.md", "docs/SOURCES.md", "docs/COMPETITOR_REVIEW.md",
    "docs/E2B_GAP_ANALYSIS.md", "docs/FIRECRACKER_CAPABILITIES.md",
    "docs/PROJECT_WORKSPACES.md", "docs/GIT_IDENTITY_AND_SYNC.md",
    "docs/SESSIONS_TASKS_KNOWLEDGE.md", "docs/RUNTIME_PROVIDERS.md",
    "docs/PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md",
    "docs/ENVIRONMENT_CATALOG_AND_SELECTION.md", "docs/E2E_TESTING.md",
    "contracts/mcp-tools.json", "contracts/mcp-legacy-tools.json",
    "examples/mcp-session-flow.json", "examples/mcp-environment-e2e-flow.json",
    "examples/project-environment-cases.json", "examples/git-resolution-cases.json",
    "checklists/requirements.csv", "scripts/requirements.txt",
]
for rel in required:
    check((ROOT / rel).is_file(), "file:" + rel)

input_files = []
for here, dirs, names in os.walk(ROOT):
    dirs[:] = sorted(d for d in dirs if d not in {
        ".git", ".venv", "node_modules", "dist", "test-results", "playwright-report", "__pycache__",
    })
    input_files.extend(Path(here) / n for n in names if n.endswith((".json", ".md")))

for path in sorted(p for p in input_files if p.suffix == ".json"):
    if path.name == "package-validation.json" or path == args.report.resolve():
        continue
    try:
        json.loads(path.read_text(encoding="utf-8"))
        check(True, "json:" + str(path.relative_to(ROOT)))
    except Exception as exc:
        check(False, "json:" + str(path.relative_to(ROOT)), str(exc))

for path in sorted(p for p in input_files if p.suffix == ".md"):
    content = path.read_text(encoding="utf-8")
    fences = sum(line.strip().startswith("```") for line in content.splitlines())
    check(fences % 2 == 0, "balanced_fences:" + str(path.relative_to(ROOT)))
    for target in re.findall(r"\[[^\]]+\]\(([^)]+)\)", content):
        if target.startswith(("http:", "https:", "microvm:", "#", "mailto:")):
            continue
        rel = target.split("#")[0]
        if rel:
            check((path.parent / rel).resolve().exists(),
                  "relative_link:" + str(path.relative_to(ROOT)) + " -> " + target)

catalog = read_json("contracts/mcp-tools.json")
tools = catalog["tools"]
by_name = {tool["name"]: tool for tool in tools}
legacy = read_json("contracts/mcp-legacy-tools.json")["tools"]
check(len(by_name) == len(tools) == catalog["tool_count"] == 132, "132_unique_tools")
check(set(legacy) <= set(by_name) and len(legacy) == 95, "preserve_95_legacy_names")
master = (ROOT / "MASTER_PROMPT.md").read_text()
mcp_doc = (ROOT / "docs/MCP_SPEC.md").read_text()
for tool in tools:
    for field in ("inputSchema", "outputSchema"):
        try:
            Draft202012Validator.check_schema(tool[field])
            check(True, "schema:" + tool["name"] + ":" + field)
        except Exception as exc:
            check(False, "schema:" + tool["name"] + ":" + field, str(exc))
        check(refs_resolve(tool[field]), "local_refs:" + tool["name"] + ":" + field)
    check(tool["inputSchema"].get("additionalProperties") is False,
          "closed_tool_arguments:" + tool["name"])
    check(tool["name"] in master, "master_contains_tool:" + tool["name"])
    check(tool["name"] in mcp_doc, "mcp_doc_contains_tool:" + tool["name"])

positive_inputs = negative_inputs = output_cases = 0
for rel in ("examples/mcp-session-flow.json", "examples/mcp-environment-e2e-flow.json"):
    flow = read_json(rel)
    for index, step in enumerate(flow.get("steps", []) + flow.get("positive_cases", [])):
        name = step["tool"]
        validator = Draft202012Validator(by_name[name]["inputSchema"], format_checker=FormatChecker())
        errors = list(validator.iter_errors(step["arguments"]))
        check(not errors, "positive_input:" + rel + ":" + str(index) + ":" + name,
              str(errors[0]) if errors else None)
        positive_inputs += 1
    for index, case in enumerate(flow.get("negative_cases", [])):
        if case.get("validation_layer", "json_schema") != "json_schema":
            continue
        name = case["tool"]
        validator = Draft202012Validator(by_name[name]["inputSchema"], format_checker=FormatChecker())
        check(not validator.is_valid(case["arguments"]),
              "negative_input:" + rel + ":" + str(index) + ":" + name)
        negative_inputs += 1
    for index, case in enumerate(flow.get("output_cases", [])):
        name = case["tool"]
        validator = Draft202012Validator(by_name[name]["outputSchema"], format_checker=FormatChecker())
        actual = validator.is_valid(case["value"])
        check(actual is case["expected_valid"], "output_case:" + rel + ":" + str(index) + ":" + name)
        output_cases += 1

vectors = {}
for rel in ("examples/git-resolution-cases.json", "examples/project-environment-cases.json"):
    data = read_json(rel)
    cases = data["cases"]
    ids = [case.get("id", case.get("case_id")) for case in cases]
    check(all(ids), "present_vector_ids:" + rel)
    check(len(set(ids)) == len(ids), "unique_vector_ids:" + rel)
    check(bool(data.get("notice")), "vector_non_execution_notice:" + rel)
    if rel.endswith("project-environment-cases.json"):
        check(all(case.get("execution_status") == "not_executed" for case in cases),
              "project_vectors_truthfully_not_executed")
        check(all(all(key in case for key in ("given", "when", "then", "evidence_required")) for case in cases),
              "project_vector_required_sections")
    vectors[rel] = len(cases)

with (ROOT / "checklists/requirements.csv").open(encoding="utf-8-sig", newline="") as stream:
    requirements = list(csv.DictReader(stream))
check(len({row["requirement_id"] for row in requirements}) == len(requirements) == 36,
      "36_unique_must_requirements")
check(all((ROOT / row["primary_spec"]).is_file() for row in requirements), "requirement_spec_paths")
check(all(row["status"] == "REQUIRED_NOT_IMPLEMENTED_IN_THIS_SPEC_PACKAGE" for row in requirements),
      "requirements_not_claimed_as_implemented")
schema_report = read_json("contracts/mcp-schema-validation.json")
digest = hashlib.sha256((ROOT / "contracts/mcp-tools.json").read_bytes()).hexdigest()
check(schema_report.get("contract_sha256") == digest, "schema_report_contract_digest")
check(schema_report.get("product_implemented") is False, "schema_report_truthfulness")

failed = [item for item in checks if not item["passed"]]
report = {
    "kind": "specification_validation_only",
    "package_version": "3.0",
    "jsonschema_version": version("jsonschema"),
    "product_implemented": False,
    "real_mcp_server_tested": False,
    "real_firecracker_tested": False,
    "real_e2b_runtime_tested": False,
    "real_e2e_tested": False,
    "tool_count": len(tools),
    "legacy_tool_count": len(legacy),
    "new_tool_count": len(set(by_name) - set(legacy)),
    "json_schema_count": len(tools) * 2,
    "positive_input_cases": positive_inputs,
    "negative_input_cases": negative_inputs,
    "output_cases": output_cases,
    "synthetic_semantic_vectors": vectors,
    "semantic_vectors_executed": False,
    "must_requirement_count": len(requirements),
    "check_count": len(checks),
    "passed": not failed,
    "failed_checks": failed,
    "checks": checks,
}
args.report.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
print(json.dumps({key: value for key, value in report.items() if key != "checks"}, ensure_ascii=False, indent=2))
sys.exit(1 if failed else 0)
