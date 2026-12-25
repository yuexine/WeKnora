"""Token windows for an operator-provided tokenizer. Preserve one result per input."""

import gzip, hashlib, math, os
from pathlib import Path

os.environ.setdefault("TOKENIZERS_PARALLELISM", "false")
from tokenizers import Tokenizer

PROMPT = "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery: "
# The running backend rejects n_tokens >= n_ctx, including the final EOS.
CAP = int(os.getenv("WK_EMBED_CAP", "4095"))
DIM = int(os.getenv("WK_EMBED_DIM", "1024"))
if not 64 <= CAP <= 65536 or not 1 <= DIM <= 65536:
    raise ValueError("Invalid embedding limits")
DIGEST = os.environ["WK_TOKENIZER_SHA256"]
raw = Path(os.getenv("WK_TOKENIZER", "/models/tokenizer.json.gz")).read_bytes()
if hashlib.sha256(raw).hexdigest() != DIGEST:
    raise RuntimeError("Invalid tokenizer")
tokenizer = Tokenizer.from_str(gzip.decompress(raw).decode())
del raw


def encode(text):
    return tokenizer.encode(text, add_special_tokens=False)


def cut(text, pos):
    # Prefer a paragraph or sentence boundary close to the token midpoint.
    radius = min(384, max(12, len(text) // 10))
    low = max(1, pos - radius)
    high = min(len(text) - 1, pos + radius)
    for level in ("\n", "。！？；!?;", " \t，、,"):
        options = [i for i in range(low, high + 1) if text[i - 1] in level]
        if options:
            i = min(options, key=lambda x: abs(pos - x))
            if text[:i].strip() and text[i:].strip():
                return i
    if 0 < pos < len(text) and text[:pos].strip() and text[pos:].strip():
        return pos
    # Only a huge leading/trailing whitespace run can leave one half empty.
    return 0


def split(text, role):
    if not isinstance(text, str) or not text.strip():
        raise ValueError("empty input")
    prefix = PROMPT if role == "query" else ""
    stack = [text]
    parts = []
    while stack:
        t = stack.pop()
        # Bound temporary encoding memory for unusually large HTTP inputs.
        if len(t) <= 32768:
            seq = encode(prefix + t)
            if len(seq) + 1 <= CAP:
                parts.append(
                    (t, max(1, len(seq) - len(encode(prefix)) if prefix else len(seq)))
                )
                continue
            pos = seq.offsets[len(seq) // 2][0] - len(prefix)
        else:
            pos = len(t) // 2
        pos = cut(t, pos)
        if not pos:
            # Empty parts cannot be embedded. Keep all non-whitespace content.
            if t.strip() == t:
                raise ValueError("unsplittable")
            stack.append(t.strip())
        else:
            stack.append(t[pos:])
            stack.append(t[:pos])
        if len(stack) + len(parts) > 256:
            raise OverflowError("too many pieces")
    return parts


def plan(items, role):
    rows = [items] if isinstance(items, str) else items
    if not isinstance(rows, list) or not 1 <= len(rows) <= 128:
        raise ValueError("invalid inputs")
    out = []
    for i, row in enumerate(rows):
        parts = split(row, role)
        out.extend((i, part, weight) for part, weight in parts)
        if len(out) > 256:
            raise OverflowError("batch too large")
    return len(rows), out


def merge(size, layout, replies):
    # The upstream normalizes every 1024-vector. Sum by content length and
    # normalize again only for a split input. Do not average unrelated rows.
    groups = [[] for _ in range(size)]
    cursor = 0
    usage = {}
    for count, reply in replies:
        data = reply["data"]
        if len(data) != count or sorted(row["index"] for row in data) != list(
            range(count)
        ):
            raise RuntimeError("bad upstream ordering")
        for row in data:
            idx, _, weight = layout[cursor + row["index"]]
            v = row["embedding"]
            if len(v) != DIM or not all(math.isfinite(x) for x in v):
                raise RuntimeError("invalid vector")
            groups[idx].append((weight, v))
        cursor += count
        for name, num in reply.get("usage", {}).items():
            if isinstance(num, int):
                usage[name] = usage.get(name, 0) + num
    if cursor != len(layout) or any(not g for g in groups):
        raise RuntimeError("missing vector")
    answer = []
    for i, parts in enumerate(groups):
        if len(parts) == 1:
            v = parts[0][1]
        else:
            v = [math.fsum(w * x[j] for w, x in parts) for j in range(DIM)]
            scale = math.hypot(*v)
            if not math.isfinite(scale) or scale <= 1e-10:
                raise RuntimeError("zero vector")
            v = [x / scale for x in v]
        answer.append(dict(object="embedding", index=i, embedding=v))
    return {**replies[0][1], "data": answer, "usage": usage}
