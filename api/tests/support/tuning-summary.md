## Tuned configuration (confirmed, high confidence)

Run it with:

```sh
vllm serve Qwen/Qwen3-32B --max-num-seqs=128
```

Give it:

| Resource | Request | Limit |
|---|---|---|
| GPUs | 2 | 2 |
| GPU memory the server takes | 70.4 GiB (KV cache 31.2 GiB) | |
| CPU | 2500m |  |
| Memory | 20Gi |  |
| /dev/shm | 8Gi (as set, not measured) | |

Sizes: medium confidence.

Measured on: Qwen/Qwen3-32B, 2 GPU(s), image vllm/vllm-openai:v0.34.0, workload chat-short@1, SLOs ttft_p95 500ms.
SLO-max: 6.5 RPS.
servtuner tuning session 01SESSION (experiment tune-qwen).
