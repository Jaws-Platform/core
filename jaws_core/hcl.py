"""Read the literal subset of native HCL used by the JAWS contract."""

import json
from pathlib import Path

import hcl2
from lark import Tree
from lark.exceptions import UnexpectedInput


REGISTRY_BLOCKS = {
    "accounts": "account",
    "pipelines": "pipeline",
    "profiles": "profile",
    "sites": "site",
    "onboarding": "onboarding",
}


def _nodes(node):
    return [child for child in node.children if isinstance(child, Tree) and child.data != "new_line_or_comment"]


class Declaration:
    def __init__(self, path: Path, kind: str):
        self.path = path
        self.source = path.read_text(encoding="utf-8")
        self.lines = {}
        self.registries = {}
        if path.suffix != ".hcl":
            raise ValueError(f"{path}: expected a .hcl declaration")
        try:
            root = hcl2.parses(self.source + "\n")
        except UnexpectedInput as exc:
            raise ValueError(f"{path}:{exc.line}:{exc.column}: invalid HCL: {exc.get_context(self.source).strip()}") from exc
        blocks = set(REGISTRY_BLOCKS.values()) if kind == "platform" else {"deployment", "job"}
        self.data = self.body(root.children[0], (), blocks)

    def load_registries(self):
        root = self.path.parent.resolve()
        for name in self.data.get("registries", []):
            block = REGISTRY_BLOCKS[name]
            path = root / "registries" / f"{name}.hcl"
            if block in self.data:
                raise self.error((block,), f"declare all {block} blocks in {path.name} when its registry is enabled")
            if path.resolve() != path or not path.is_file():
                raise self.error(("registries",), f"expected a regular file at {path} in the platform checkout")
            registry = Declaration(path, "platform")
            for field in registry.data:
                if field != block:
                    raise registry.error((field,), f"{path.name} accepts only {block} blocks")
            self.data[block] = registry.data.get(block, {})
            self.registries[block] = registry

    def error(self, field, message):
        key = tuple(field)
        if key and key[0] in self.registries:
            return self.registries[key[0]].error(key, message)
        while key and key not in self.lines:
            key = key[:-1]
        line = self.lines.get(key, 1)
        location = ".".join(map(str, field))
        return ValueError(f"{self.path}:{line}: {location or 'declaration'}: {message}")

    def string(self, node, field):
        raw = self.source[node.meta.start_pos:node.meta.end_pos]
        # The review contract permits literal, JSON-escaped text only.
        if "${" in raw or "%{" in raw:
            raise self.error(field, "templates are unsupported; use a literal string")
        try:
            return json.loads(raw)
        except ValueError as exc:
            raise self.error(field, "expected a quoted literal with JSON-compatible escapes") from exc

    def literal(self, node, field):
        nodes = _nodes(node)
        kind = node.data
        if kind == "expr_term" and len(node.children) == 1:
            return self.literal(nodes[0], field)
        if kind == "string":
            return self.string(node, field)
        if kind == "int_lit":
            return int(self.source[node.meta.start_pos:node.meta.end_pos])
        if kind == "identifier" and str(node.children[0]) in ("true", "false"):
            return str(node.children[0]) == "true"
        if kind == "tuple":
            return [self.literal(item, (*field, i)) for i, item in enumerate(nodes)]
        if kind == "object":
            result = {}
            for elem in nodes:
                key_node, value = _nodes(elem)
                key = key_node.children[0]
                if key.data == "identifier":
                    name = str(key.children[0])
                elif key.data == "string":
                    name = self.string(key, field)
                else:
                    raise self.error(field, "expected a literal field name")
                child = (*field, name)
                self.lines[child] = elem.meta.line
                if name in result:
                    raise self.error(child, "duplicate field")
                result[name] = self.literal(value, child)
            return result
        raise self.error(field, "expected a literal value; expressions and function calls are unsupported")

    def body(self, body, prefix, blocks):
        result = {}
        previous_end_line = 0
        for item in _nodes(body):
            name, *rest = _nodes(item)
            key = str(name.children[0])
            field = (*prefix, key)
            self.lines[field] = item.meta.line
            if item.meta.line == previous_end_line:
                raise self.error(field, "put each body attribute or block on a separate line")
            previous_end_line = item.meta.end_line
            if item.data == "attribute":
                if key in blocks:
                    raise self.error(field, "expected a labeled block")
                if key in result:
                    raise self.error(field, "duplicate attribute")
                result[key] = self.literal(rest[0], field)
            else:
                if key not in blocks or len(rest) != 2 or rest[0].data != "string":
                    raise self.error(field, "expected a supported block with one quoted label")
                label = self.string(rest[0], field)
                entries = result.setdefault(key, {})
                child = (*field, label)
                self.lines[child] = item.meta.line
                if label in entries:
                    raise self.error(child, "duplicate block label")
                entries[label] = self.body(rest[1], child, set())
        return result
