"""Internal BGE CPU service. No internet access, no prompt or body logging."""

import asyncio, hmac, os, math
from concurrent.futures import ThreadPoolExecutor
import numpy as np
import onnxruntime as ort
from aiohttp import web
from tokenizers import Tokenizer

pool = ThreadPoolExecutor(max_workers=1)
token = ("Bearer " + os.environ["LOCAL_MODEL_KEY"]).encode()
opts = ort.SessionOptions()
opts.intra_op_num_threads = int(os.getenv("WK_BGE_THREADS", "3"))
opts.inter_op_num_threads = 1
opts.add_session_config_entry("session.intra_op.allow_spinning", "0")
opts.log_severity_level = 3


class Encoder:
    def __init__(self, name):
        self.enc = Tokenizer.from_file("/models/" + name + ".json")
        self.enc.enable_truncation(max_length=512)
        self.enc.enable_padding(
            pad_id=self.enc.token_to_id("[PAD]" if name == "embed" else "<pad>")
        )
        self.sess = ort.InferenceSession(
            "/models/" + name + ".onnx", opts, providers=["CPUExecutionProvider"]
        )
        self.names = [v.name for v in self.sess.get_inputs()]

    def run(self, inputs):
        items = self.enc.encode_batch(inputs)
        args = dict(
            input_ids=[x.ids for x in items],
            attention_mask=[x.attention_mask for x in items],
            token_type_ids=[x.type_ids for x in items],
        )
        pred = self.sess.run(
            None, {k: np.asarray(args[k], dtype=np.int64) for k in self.names}
        )[0]
        return pred, sum(map(sum, args["attention_mask"]))


embedder, ranker = Encoder("embed"), Encoder("rank")
slots = asyncio.Semaphore(4)


def embed(items):
    data = []
    total = 0
    for i in range(0, len(items), 8):
        v, n = embedder.run(items[i : i + 8])
        cls = v[:, 0, :]
        cls /= np.maximum(np.linalg.norm(cls, axis=1, keepdims=True), 1e-12)
        if cls.shape[1] != 512 or not np.isfinite(cls).all():
            raise ValueError("invalid vector")
        for row in cls:
            data.append(
                dict(object="embedding", index=len(data), embedding=row.tolist())
            )
        total += n
    return dict(
        object="list",
        model=os.getenv("WK_BGE_MODEL", "bge-small-zh-v1.5"),
        data=data,
        usage=dict(prompt_tokens=total, total_tokens=total),
    )


def rerank(q, docs, count):
    results = []
    for i in range(0, len(docs), 4):
        pred, _ = ranker.run([(q, d) for d in docs[i : i + 4]])
        for logit in pred.reshape(-1):
            score = 1.0 / (1.0 + math.exp(-max(-60, min(60, float(logit)))))
            results.append(dict(index=len(results), relevance_score=score))
    results.sort(key=lambda x: x["relevance_score"], reverse=True)
    return dict(
        model=os.getenv("WK_BGE_RANK_MODEL", "bge-reranker-base"),
        results=results[:count],
    )


async def serve(request):
    if not hmac.compare_digest(
        request.headers.get("Authorization", "").encode(), token
    ):
        raise web.HTTPUnauthorized()
    if slots.locked():
        raise web.HTTPServiceUnavailable()
    async with slots:
        try:
            data = await request.json()
            is_embed = request.path.endswith("/embeddings")
            docs = data["input" if is_embed else "documents"]
            if isinstance(docs, str):
                docs = [docs]
            if (
                not isinstance(docs, list)
                or not 1 <= len(docs) <= 256
                or not all(isinstance(d, str) for d in docs)
            ):
                raise ValueError()
            if is_embed:
                job = (embed, docs)
            else:
                if not isinstance(data["query"], str):
                    raise ValueError()
                job = (
                    rerank,
                    data["query"],
                    docs,
                    max(1, int(data.get("top_n") or len(docs))),
                )
        except (ValueError, KeyError, TypeError):
            raise web.HTTPBadRequest()
        result = await asyncio.get_running_loop().run_in_executor(pool, *job)
        return web.json_response(result)


async def health(request):
    return web.json_response({"ready": True})


app = web.Application(client_max_size=8 * 1024 * 1024)
app.router.add_post("/v1/embeddings", serve)
app.router.add_post("/v1/rerank", serve)
app.router.add_get("/health", health)
web.run_app(app, host="0.0.0.0", port=8091, access_log=None)
