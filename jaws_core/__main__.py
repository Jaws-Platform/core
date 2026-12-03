"""Local operation preview and contract review."""

import argparse
import sys
from pathlib import Path

from .config import check_evaluators, check_platform, check_project, read_declaration, read_inventory, resolve_site
from .planner import plan_site


def main() -> int:
    parser = argparse.ArgumentParser(prog="jaws-core")
    commands = parser.add_subparsers(dest="command", required=True)
    review = commands.add_parser("validate", help="Validate platform and project HCL without executing operations")
    review.add_argument("--platform", type=Path, required=True)
    review.add_argument("--project", type=Path, nargs="+", required=True)
    preview = commands.add_parser("preview", help="Compare a public site build with a local destination inventory")
    preview.add_argument("--platform", type=Path, required=True, help="Platform HCL")
    preview.add_argument("--project", type=Path, required=True, help="Project HCL")
    preview.add_argument("--repository", required=True, help="Simulated owner/repository")
    preview.add_argument("--deployment", "--workflow", required=True, help="Project deployment label")
    preview.add_argument("--artifact", type=Path, required=True, help="Local build artifact root")
    preview.add_argument("--inventory", type=Path, required=True, help="Local JSON destination inventory")
    args = parser.parse_args()
    try:
        hub = read_declaration(args.platform, "platform")
        check_platform(hub)
        if args.command == "validate":
            summaries = {}
            projects = {}
            for path in args.project:
                project = read_declaration(path, "project")
                name = project.data["project"]
                if name in projects:
                    raise project.error(("project",), "duplicate project in review set")
                projects[name] = check_project(hub, project)
                ops = projects[name]
                summaries[name] = ", ".join(f"{kind} {label} -> {alias}" for label, (kind, alias) in ops.items())
            check_evaluators(hub, projects)
            for name, summary in summaries.items():
                print(f"{name}: {summary or 'no delegated operations'}")
            return 0
        project = read_declaration(args.project, "project")
        binding = resolve_site(hub, project, args.deployment, args.repository)
        inventory = read_inventory(args.inventory, binding.site)
        plan = plan_site(args.artifact, binding.directory, binding.owned_files, inventory)
    except (ValueError, OSError, RecursionError) as exc:
        print(f"{args.command.capitalize()} rejected: {exc}", file=sys.stderr)
        return 2
    print(f"Local preview of {binding.project}/{args.deployment} at {binding.url} ({binding.site})")
    for action, key in plan:
        print(f"{action}\t{key}")
    if any(action == "conflict" for action, _ in plan):
        print("Blocked: the build contains keys outside the publisher's ownership.")
        return 1
    if any(action == "remove" for action, _ in plan):
        print("Review proposed removals. These publisher-owned files are absent from the build.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
