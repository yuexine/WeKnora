"""Optional verified Redis and Neo4j exports and deployment inventory."""

import base64, hashlib, http.client, json, os, subprocess, sys, tempfile
from pathlib import Path


def inventory(folder):
    base = Path(folder).resolve(strict=True)
    files = {}
    for item in sorted(base.rglob("*")):
        if item.is_symlink():
            raise ValueError("stage real deployment files, not symlinks")
        if item.is_dir():
            continue
        if not item.is_file():
            raise ValueError("unexpected file type")
        with item.open("rb") as f:
            files[str(item.relative_to(base))] = hashlib.file_digest(
                f, "sha256"
            ).hexdigest()
    if not files:
        raise ValueError("empty deployment")
    return files


def redis():
    with tempfile.TemporaryDirectory() as directory:
        p = Path(directory) / "snapshot.rdb"
        subprocess.run(
            ["redis-cli", "--rdb", str(p)],
            check=True,
            stdout=subprocess.DEVNULL,
            timeout=300,
        )
        subprocess.run(
            ["redis-check-rdb", str(p)],
            check=True,
            stdout=subprocess.DEVNULL,
            timeout=120,
        )
        with p.open("rb") as f:
            import shutil

            shutil.copyfileobj(f, sys.stdout.buffer)


def validate(rows):
    nodes, edges = rows
    ids = {r["row"][0] for r in nodes["data"]}
    if len(ids) != len(nodes["data"]) or any(
        r["row"][0] not in ids or r["row"][-1] not in ids for r in edges["data"]
    ):
        raise ValueError("incomplete graph")
    return rows


def graph():
    # One transaction for small deployments. Large installations use native exports.
    client = http.client.HTTPSConnection(os.environ["WK_GRAPH_HOST"], timeout=60)
    key = Path(os.environ["WK_GRAPH_AUTH_FILE"]).read_bytes().strip()
    queries = [
        "MATCH (n) RETURN elementId(n),labels(n),properties(n)",
        "MATCH (a)-[r]->(b) RETURN elementId(a),type(r),properties(r),elementId(b)",
    ]
    try:
        client.request(
            "POST",
            "/db/neo4j/tx/commit",
            json.dumps({"statements": [{"statement": q} for q in queries]}),
            {
                "Authorization": "Basic " + base64.b64encode(key).decode(),
                "Content-Type": "application/json",
                "Accept": "application/json",
            },
        )
        r = client.getresponse()
        if r.status != 200:
            raise RuntimeError("graph export failed")
        data = json.loads(r.read(64 << 20))
        if data["errors"]:
            raise RuntimeError("graph query failed")
        return validate(data["results"])
    finally:
        client.close()


if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "redis":
        redis()
    elif cmd == "graph":
        json.dump(graph(), sys.stdout)
    elif cmd == "manifest":
        json.dump(inventory(os.environ["WK_DEPLOY_FILES"]), sys.stdout, sort_keys=True)
    else:
        raise SystemExit(2)
