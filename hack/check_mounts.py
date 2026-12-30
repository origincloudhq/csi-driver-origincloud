#!/usr/bin/env python3
"""Fails if a container mounts the host's /dev with Bidirectional propagation.

Whatever is mounted under such a container's /dev reaches the host and stays
there, its termination message file (/dev/termination-log) among it. Once the
pod is gone, the host keeps a mount on a deleted file, and no later container
can mount over it, so it can't start.

Reads a multi-document YAML stream (kubectl kustomize deploy/) from the file
given, or stdin, and reports every Bidirectional volume mount that is at or
under /dev, or whose hostPath is /dev, under it or holds it.

Exits 1 when it found any, 0 otherwise.
"""

import posixpath
import sys

import yaml


def pod_specs(obj):
    """Yields every pod spec in an object, wherever its kind nests it."""
    if isinstance(obj, dict):
        if isinstance(obj.get("containers"), list):
            yield obj
        for value in obj.values():
            yield from pod_specs(value)
    elif isinstance(obj, list):
        for value in obj:
            yield from pod_specs(value)


def under(path, parent):
    return posixpath.commonpath([posixpath.normpath(path), parent]) == parent


def check_pod_spec(where, spec):
    host_paths = {
        v.get("name"): v["hostPath"]["path"]
        for v in spec.get("volumes") or []
        if "hostPath" in v
    }
    problems = []
    for c in (spec.get("initContainers") or []) + spec["containers"]:
        for m in c.get("volumeMounts") or []:
            if m.get("mountPropagation") != "Bidirectional":
                continue
            host = host_paths.get(m.get("name"))
            if under(m["mountPath"], "/dev") or (
                host is not None and (under(host, "/dev") or under("/dev", posixpath.normpath(host)))
            ):
                problems.append(
                    f"{where} container {c.get('name')}: mounts {host or m.get('name')} "
                    f"at {m['mountPath']} with Bidirectional propagation"
                )
    return problems


def main():
    stream = open(sys.argv[1]) if len(sys.argv) > 1 else sys.stdin
    with stream:
        docs = [d for d in yaml.safe_load_all(stream) if isinstance(d, dict)]
    if not docs:
        print("no manifests to check", file=sys.stderr)
        return 1
    problems = []
    for doc in docs:
        where = f"{doc.get('kind')} {(doc.get('metadata') or {}).get('name')}"
        for spec in pod_specs(doc):
            problems.extend(check_pod_spec(where, spec))
    for p in problems:
        print(p, file=sys.stderr)
    if problems:
        print(f"{len(problems)} Bidirectional mount(s) of /dev in the manifests", file=sys.stderr)
        return 1
    print(f"no Bidirectional mount of /dev in {len(docs)} objects")
    return 0


if __name__ == "__main__":
    sys.exit(main())
