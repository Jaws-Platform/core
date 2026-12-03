"""Local publication of a reviewed plan in an operator-controlled workspace."""

from contextlib import ExitStack, contextmanager
from dataclasses import asdict
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
from tempfile import TemporaryDirectory

from .config import _unique_fields
from .planner import compare_site, directory_hashes, hashes_at, open_directory, validate_key


def locations(args):
    target = args.target.resolve(strict=True)
    artifact = args.artifact.resolve(strict=True)
    receipt = args.plan.resolve()
    if target == target.parent or artifact.is_relative_to(target) or target.is_relative_to(artifact):
        raise ValueError("choose separate artifact and local target directories")
    if receipt.is_relative_to(target) or receipt.is_relative_to(artifact):
        raise ValueError("keep the plan file outside the target and artifact")
    return target, artifact


def context(args, binding, target, fd):
    info = os.fstat(fd)
    return {
        "version": 1, "target": str(target), "device": info.st_dev, "inode": info.st_ino,
        "deployment": args.deployment, "repository": args.repository,
        "binding": {**asdict(binding), "owned_files": sorted(binding.owned_files)},
    }


def save_plan(args, binding):
    target, artifact = locations(args)
    with open_directory(target) as fd:
        fcntl.flock(fd, fcntl.LOCK_SH)
        before = hashes_at(fd)
        build = directory_hashes(artifact, binding.directory)
        plan = compare_site(build, set(binding.owned_files), before)
        if not any(action == "conflict" for action, _ in plan):
            record = {"context": context(args, binding, target, fd), "before": before, "build": build}
            with args.plan.open("x", encoding="utf-8") as output:
                json.dump(record, output, indent=2, sort_keys=True)
                output.write("\n")
    return plan


@contextmanager
def parent_of(root_fd, key, *, create=False):
    parts = validate_key(key).split("/")
    with ExitStack() as stack:
        fd = root_fd
        for part in parts[:-1]:
            if create:
                try:
                    os.mkdir(part, dir_fd=fd)
                except FileExistsError:
                    pass
            fd = stack.enter_context(open_directory(part, fd))
        yield fd, parts[-1]


def open_file(fd, name):
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    stream = os.fdopen(os.open(name, flags, dir_fd=fd), "rb")
    if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
        stream.close()
        raise ValueError(f"expected a regular file: {name}")
    return stream


def verify_snapshot(actual, expected, *, label, completed=None):
    for key in sorted(actual.keys() | expected.keys()):
        if actual.get(key) == expected.get(key):
            continue
        if completed is not None and actual.get(key) == completed.get(key):
            continue
        raise ValueError(f"{label} changed at {key!r}; create a fresh preview")


def stage_file(src, directory, key, staged, expected):
    source_key = key if directory == "." else f"{directory}/{key}"
    with parent_of(src, source_key) as (fd, name), open_file(fd, name) as source:
        with staged.open("xb") as out:
            shutil.copyfileobj(source, out)
    with staged.open("rb") as stream:
        if hashlib.file_digest(stream, "sha256").hexdigest() != expected:
            raise ValueError(f"artifact changed at {key!r}; create a fresh preview")


def replace_or_remove(target_fd, key, previous, staged):
    with parent_of(target_fd, key, create=staged is not None) as (fd, name):
        mode = None
        try:
            with open_file(fd, name) as current:
                mode = os.fstat(current.fileno()).st_mode & 0o777
                digest = hashlib.file_digest(current, "sha256").hexdigest()
        except FileNotFoundError:
            digest = None
        if digest != previous:
            raise ValueError(f"target changed at {key!r}; create a fresh preview")
        if staged is None:
            os.unlink(name, dir_fd=fd)
        else:
            if mode is not None:
                staged.chmod(mode)
            os.replace(staged, name, dst_dir_fd=fd)


def publish(args, binding):
    target, artifact = locations(args)
    record = json.loads(args.plan.read_text(encoding="utf-8"), object_pairs_hook=_unique_fields)
    with open_directory(target) as target_fd:
        fcntl.flock(target_fd, fcntl.LOCK_EX)
        if not isinstance(record, dict) or record.get("context") != context(args, binding, target, target_fd):
            raise ValueError("plan does not match this target, deployment or current site binding")
        before, expected_build = record.get("before"), record.get("build")
        if not isinstance(before, dict) or not isinstance(expected_build, dict):
            raise ValueError("invalid plan inventories")
        for inventory in (before, expected_build):
            for key, digest in inventory.items():
                validate_key(key)
                if not isinstance(digest, str) or len(digest) != 64 or any(c not in "0123456789abcdef" for c in digest):
                    raise ValueError(f"invalid plan digest at {key!r}")

        build = directory_hashes(artifact, binding.directory)
        verify_snapshot(build, expected_build, label="artifact")
        owned = set(binding.owned_files)
        if outside := build.keys() - owned:
            raise ValueError(f"unowned artifact file: {min(outside)}")
        desired = {key: digest for key, digest in before.items() if key not in owned} | build
        actual = hashes_at(target_fd)
        verify_snapshot(actual, before, label="target", completed=desired if args.resume else None)
        changes = [key for key in sorted(owned) if actual.get(key) != desired.get(key)]

        # Stage complete files outside the served tree. A killed publisher leaves only
        # complete old or new files in the target, even in the middle of a large copy.
        with TemporaryDirectory(prefix=".jaws-publish-", dir=target.parent) as staging, open_directory(artifact) as src:
            for index, key in enumerate(changes):
                staged = None
                if key in build:
                    staged = Path(staging) / str(index)
                    stage_file(src, binding.directory, key, staged, build[key])
                replace_or_remove(target_fd, key, actual.get(key), staged)
        verify_snapshot(hashes_at(target_fd), desired, label="published target")
        return len(changes)
