"""Validate native HCL and bind project operations to the platform."""

import json
import re
from dataclasses import dataclass
from pathlib import Path

from jsonschema import Draft202012Validator

from .hcl import Declaration
from .planner import validate_key


SCHEMAS = Path(__file__).resolve().parents[1] / "vendor" / "contract" / "schema"
DEPLOYMENTS = {"site-publish", "private-site", "container-service", "databricks-workspace"}
SITES = {"site-publish", "private-site"}


def read_declaration(path: Path, kind: str) -> Declaration:
    declaration = Declaration(path, kind)
    schema = json.loads((SCHEMAS / f"{kind}.schema.json").read_text(encoding="utf-8"))
    validator = Draft202012Validator(schema, format_checker=Draft202012Validator.FORMAT_CHECKER)
    if kind == "platform" and "registries" in declaration.data:
        registry_names = validator.evolve(schema=schema["properties"]["registries"])
        error = next(registry_names.iter_errors(declaration.data["registries"]), None)
        if error:
            raise declaration.error(("registries", *error.absolute_path), error.message)
        declaration.load_registries()
    error = next(validator.iter_errors(declaration.data), None)
    if error:
        field = tuple(error.absolute_path)
        if error.validator == "additionalProperties" and error.validator_value is False:
            unknown = sorted(error.instance.keys() - error.schema.get("properties", {}).keys())
            field = (*field, unknown[0])
        raise declaration.error(field, error.message)
    return declaration


def release_steps(pipeline):
    for stage in pipeline.get("stages", []):
        yield from stage.get("before_deploy", [])
        yield from stage.get("after_deploy", [])


def check_evaluators(hub: Declaration, reviewed: dict) -> None:
    for name, pipeline in hub.data.get("pipeline", {}).items():
        field = ("pipeline", name, "stages")
        for step in release_steps(pipeline):
            evidence = step.get("verified_evaluation")
            if evidence is None:
                continue
            producer, separator, job = evidence["producer"].partition("/")
            if not separator or not job or "/" in job or producer not in hub.data["onboarding"]:
                raise hub.error(field, "expected an onboarded project/job producer")
            if producer in reviewed:
                operation = reviewed[producer].get(job)
                if not operation or hub.data["pipeline"][operation[1]].get("evaluation") != "sprt":
                    raise hub.error(field, f"{producer}/{job} must be an SPRT evaluation job")


def check_platform(hub: Declaration) -> None:
    data = hub.data
    pipelines = data.get("pipeline", {})
    sites = data.get("site", {})
    accounts = data.get("account", {})
    if "tooling_account" in data and data["tooling_account"] not in accounts:
        raise hub.error(("tooling_account",), "select a registered tooling account")
    ids = {}
    for alias, account in accounts.items():
        account_id = account["aws_account_id"]
        if account_id in ids:
            raise hub.error(("account", alias, "aws_account_id"), f"account ID already registered under {ids[account_id]!r}")
        ids[account_id] = alias
    check_evaluators(hub, {})
    for name, pipeline in pipelines.items():
        profiles = pipeline.get("allowed_profiles", []) + ([pipeline["profile"]] if "profile" in pipeline else [])
        for profile in profiles:
            if profile not in data.get("profile", {}):
                raise hub.error(("pipeline", name), f"unknown profile {profile!r}")
        for step in release_steps(pipeline):
            if "test" in step and "acceptance_test" not in pipeline["project_inputs"]:
                raise hub.error(("pipeline", name, "stages"), "test step requires a delegated acceptance_test")
    for name, entry in data["onboarding"].items():
        field = ("onboarding", name)
        target = entry.get("site")
        if target is not None and target not in sites:
            raise hub.error((*field, "site"), f"unknown site {target!r}")
        for environment, account in entry.get("environments", {}).items():
            if account not in accounts:
                raise hub.error((*field, "environments", environment), f"unknown account {account!r}")
        for alias in entry["pipelines"]:
            if alias not in pipelines:
                raise hub.error((*field, "pipelines"), f"unknown pipeline {alias!r}")
            pipeline = pipelines[alias]
            if pipeline["workload"] in SITES:
                if target is None:
                    raise hub.error(field, f"{alias!r} requires a site")
                private = bool(sites[target].get("audience"))
                if private != (pipeline["workload"] == "private-site"):
                    raise hub.error((*field, "site"), "site audience and pipeline disagree")
            if pipeline["workload"] == "container-service":
                stages = [s["target"] for s in pipeline["stages"]]
                if len(stages) != len(set(stages)) or not set(stages) <= entry.get("environments", {}).keys():
                    raise hub.error(field, "release stages need distinct, bound environments")
                if not entry.get("image_sources"):
                    raise hub.error(field, "service releases require an approved image source")


def check_project(hub: Declaration, project: Declaration, repository: str | None = None) -> dict:
    project_id = project.data["project"]
    entry = hub.data["onboarding"].get(project_id)
    if entry is None:
        raise project.error(("project",), f"{project_id!r} is not onboarded")
    expected = entry["organization"] + "/" + entry["repository"]
    if repository is not None and repository != expected:
        raise project.error(("project",), f"repository {repository!r} does not match {expected!r}")
    operations = {}
    for kind in ("deployment", "job"):
        for name, operation in project.data.get(kind, {}).items():
            field = (kind, name)
            alias = operation["uses"]
            if name in operations:
                raise project.error(field, "operation name already used in this project")
            if alias not in entry["pipelines"]:
                raise project.error((*field, "uses"), f"onboarding does not grant pipeline {alias!r}")
            pipeline = hub.data["pipeline"][alias]
            expected_kind = "deployment" if pipeline["workload"] in DEPLOYMENTS else "job"
            if kind != expected_kind:
                raise project.error(field, f"{alias!r} requires a {expected_kind} block")
            inputs = operation.get("inputs", {})
            delegated = set(pipeline["project_inputs"])
            for key in sorted(inputs.keys() - delegated):
                reason = "the platform binds the site in onboarding" if key == "site" else "input not delegated by this pipeline"
                raise project.error((*field, "inputs", key), reason)
            if missing := sorted(delegated - inputs.keys()):
                raise project.error((*field, "inputs"), f"missing required input {missing[0]!r}")
            check_inputs(project, (*field, "inputs"), inputs, pipeline)
            operations[name] = (kind, alias)
    return operations


def check_inputs(project: Declaration, field: tuple, inputs: dict, pipeline: dict) -> None:
    policy = {"paths": "allowed_paths", "reads": "reads", "dataset": "reads", "output": "writes", "profile": "allowed_profiles"}
    for key, value in inputs.items():
        location = (*field, key)
        if key in ("paths", "reads"):
            if not isinstance(value, list) or not value:
                raise project.error(location, "expected a nonempty list")
            selected = value
        else:
            if not isinstance(value, str):
                raise project.error(location, "expected a string")
            selected = [value]
        if key in policy and not set(selected) <= set(pipeline.get(policy[key], [])):
            raise project.error(location, f"selection outside platform {policy[key]}")
        if key in ("directory", "entrypoint", "manifest", "audit_file", "settings", "openings", "acceptance_test"):
            if key == "directory" and value == ".":
                continue
            try:
                validate_key(value)
            except ValueError as exc:
                raise project.error(location, str(exc)) from exc


@dataclass(frozen=True)
class SiteBinding:
    project: str
    site: str
    url: str
    directory: str
    owned_files: tuple[str, ...]


def resolve_site(hub: Declaration, project: Declaration, deployment: str, repository: str) -> SiteBinding:
    ops = check_project(hub, project, repository)
    if deployment not in ops or ops[deployment][0] != "deployment":
        raise project.error(("deployment",), f"no deployment {deployment!r}")
    pipeline = hub.data["pipeline"][ops[deployment][1]]
    if pipeline["workload"] != "site-publish":
        raise project.error(("deployment", deployment), f"{pipeline['workload']!r} is design-only; Core previews public site-publish only")
    project_id = project.data["project"]
    alias = hub.data["onboarding"][project_id]["site"]
    site = hub.data["site"][alias]
    directory = project.data["deployment"][deployment]["inputs"]["directory"]
    return SiteBinding(project_id, alias, site["url"], directory, tuple(site["owned_files"]))


def _unique_fields(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"inventory: duplicate field {key!r}")
        result[key] = value
    return result


def read_inventory(path: Path, destination: str) -> dict[str, str]:
    data = json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=_unique_fields)
    if not isinstance(data, dict) or data.keys() != {"destination", "files"}:
        raise ValueError("inventory must contain exactly 'destination' and 'files'")
    if data["destination"] != destination:
        raise ValueError(f"inventory.destination must match the enrolled destination {destination!r}")
    if not isinstance(data["files"], dict):
        raise ValueError("inventory.files must map relative file keys to SHA-256 digests")
    for key, digest in data["files"].items():
        validate_key(key)
        if not isinstance(digest, str) or not re.fullmatch("[0-9a-f]{64}", digest):
            raise ValueError(f"inventory.files[{key!r}]: expected a lowercase SHA-256 hex digest")
    return data["files"]
