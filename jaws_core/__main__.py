"""Local operation preview and contract review."""

import argparse
import sys
from pathlib import Path

from .config import check_evaluators, check_platform, check_project, read_declaration, read_inventory, resolve_site
from .planner import plan_site
from .publish import publish, save_plan


def main() -> int:
    parser = argparse.ArgumentParser(prog="jaws-core")
    commands = parser.add_subparsers(dest="command", required=True)
    review = commands.add_parser("validate", help="Validate platform and project HCL without executing operations")
    review.add_argument("--platform", type=Path, required=True)
    review.add_argument("--project", type=Path, nargs="+", required=True)
    preview = commands.add_parser("preview", help="Preview changes to a public site")
    apply = commands.add_parser("publish", help="Apply a reviewed plan to a local site directory")
    for command in (preview, apply):
        command.add_argument("--platform", type=Path, required=True)
        command.add_argument("--project", type=Path, required=True)
        command.add_argument("--repository", required=True, help="Simulated owner/repository")
        command.add_argument("--deployment", "--workflow", required=True, help="Project deployment label")
        command.add_argument("--artifact", type=Path, required=True, help="Local build artifact root")
    source = preview.add_mutually_exclusive_group(required=True)
    source.add_argument("--inventory", type=Path, help="Local JSON destination inventory")
    source.add_argument("--target", type=Path, help="Existing local site directory")
    preview.add_argument("--plan", type=Path, help="New file for the reviewed local plan")
    apply.add_argument("--target", type=Path, required=True)
    apply.add_argument("--plan", type=Path, required=True)
    apply.add_argument("--resume", action="store_true", help="Accept already applied changes from this plan")
    args = parser.parse_args()
    if args.command == "preview" and bool(args.target) != bool(args.plan):
        preview.error("--target and --plan must be supplied together")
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
        if args.command == "publish":
            count = publish(args, binding)
            print(f"Verified local publication of {binding.project}/{args.deployment}: {count} file(s) changed")
            return 0
        if args.target:
            plan = save_plan(args, binding)
        else:
            inventory = read_inventory(args.inventory, binding.site)
            plan = plan_site(args.artifact, binding.directory, binding.owned_files, inventory)
    except (ValueError, OSError, RecursionError) as exc:
        print(f"{args.command.capitalize()} rejected: {exc}", file=sys.stderr)
        return 2
    location = f" in {args.target.resolve()}" if args.target else ""
    print(f"Local preview of {binding.project}/{args.deployment} at {binding.url} ({binding.site}){location}")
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
