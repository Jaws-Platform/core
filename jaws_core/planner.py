"""Read a site artifact and preview changes to its publisher-owned keys."""

import hashlib
import os
import stat
from collections.abc import Collection, Iterator
from contextlib import ExitStack, contextmanager
from pathlib import Path


def validate_key(value: str) -> str:
    """Return the canonical relative file key, or reject it without normalizing."""
    if not isinstance(value, str) or not value:
        raise ValueError(f"Expected a nonempty relative file key, got {value!r}")
    if "\\" in value or any(ord(char) < 32 or ord(char) == 127 for char in value):
        raise ValueError(f"Invalid character in file key {value!r}")
    if any(part in {"", ".", ".."} for part in value.split("/")):
        raise ValueError(f"Expected a canonical relative file key, got {value!r}")
    return value


@contextmanager
def open_directory(name: str | Path, parent: int | None = None) -> Iterator[int]:
    # Resolve each directory from its open parent so links cannot redirect a read.
    fd = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
    try:
        yield fd
    finally:
        os.close(fd)


def _build_hashes(directory_fd: int, prefix: str = "") -> Iterator[tuple[str, str]]:
    for name in sorted(os.listdir(directory_fd)):
        key = validate_key(prefix + name)
        mode = os.stat(name, dir_fd=directory_fd, follow_symlinks=False).st_mode
        if stat.S_ISDIR(mode):
            with open_directory(name, directory_fd) as child:
                yield from _build_hashes(child, key + "/")
        elif stat.S_ISREG(mode):
            # Nonblocking open also avoids hanging if an entry changes to a FIFO.
            flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
            with os.fdopen(os.open(name, flags, dir_fd=directory_fd), "rb") as source:
                if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                    raise ValueError(f"Artifact entry is no longer a regular file: {key!r}")
                digest = hashlib.file_digest(source, "sha256").hexdigest()
            yield key, digest
        else:
            raise ValueError(f"Artifact contains a symlink or special file: {key!r}")


def plan_site(
    artifact_root: Path,
    directory: str,
    owned_keys: Collection[str],
    remote: dict[str, str],
) -> list[tuple[str, str]]:
    """Return (action, key) pairs sorted by key. Remote values are SHA-256 hashes."""
    owned = {validate_key(key) for key in owned_keys}
    for key in remote:
        validate_key(key)
    return compare_site(directory_hashes(artifact_root, directory), owned, remote)


def directory_hashes(root: Path, directory: str = ".") -> dict[str, str]:
    parts = [] if directory == "." else validate_key(directory).split("/")
    with ExitStack() as stack:
        fd = stack.enter_context(open_directory(root))
        for part in parts:
            fd = stack.enter_context(open_directory(part, fd))
        return hashes_at(fd)


def hashes_at(fd: int) -> dict[str, str]:
    return dict(_build_hashes(fd))


def compare_site(build, owned, remote):
    plan = []
    for key in sorted(build.keys() | remote.keys()):
        if key not in owned:
            action = "conflict" if key in build else "retain"
        elif key not in build:
            action = "remove"
        elif key not in remote:
            action = "add"
        elif build[key] == remote[key]:
            action = "unchanged"
        else:
            action = "overwrite"
        plan.append((action, key))
    return plan
