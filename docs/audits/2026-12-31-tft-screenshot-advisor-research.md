# TFT Screenshot Advisor Research and Under-8 GB Design (HOME-2864)

_Prepared on 2026-12-31 for `HOME-2864` (unblocking `HOME-2865`, `HOME-2866`, `HOME-2867`, `HOME-2869`, `HOME-2870`, and `HOME-2872`). Every external claim carries a source URL opened during this research. Every number is marked `(published)` or `(estimate)`._

## Executive recommendation

1. **Proceed with a Live-Game Advisor PoC under Joe's game theory pilot authorization.** Riot Games' public Teamfight Tactics Developer Policy ([developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft)) prohibits real-time dynamic recommendations and live opponent-board scouting trackers for general third-party apps ([support-leagueoflegends.riotgames.com](https://support-leagueoflegends.riotgames.com/hc/en-us/articles/225266848-Third-Party-Applications)). Joe confirmed on 2026-12-31 ([HOME-2864#comment-42544](https://factory-plan.jomcgi.dev/factory/issue/HOME-2864#comment-42544)) that this work is a game theory pilot with permission to bypass that TFT policy restriction, while keeping video-only capture that never touches the game client.
2. **Recommended local stack on `storage-1` (AMD Radeon RX 5700 XT 8 GB VRAM, Linux, ~3.9 GB free pod RAM):**
   - **Extraction (CPU):** Fixed 16:9 ROI crops with `RapidOCR` (ONNX Runtime CPU) for text and numbers, OpenCV `matchTemplate` against CommunityDragon icons for items and traits, and a small `YOLOv8n` or `YOLOv11n` ONNX detector on CPU for 3D board units and star levels. Total GPU VRAM: `0 GB` `(estimate)`; pod RAM: `0.5 to 0.8 GB` `(estimate)`.
   - **Decision model (RX 5700 XT via Vulkan RADV):** `perplexity-ai/pplx-decider-flash-v1.3` (`Qwen/Qwen3.5-4B`, Apache 2.0) served text-only (no vision projector) via the `vblanco20-1/llama.cpp` `pplx-decider-v4-macaq` branch compiled with `-DGGML_VULKAN=ON` ([vblanco/pplx-decider-flash-v1.3-GGUF](https://huggingface.co/vblanco/pplx-decider-flash-v1.3-GGUF)). Use `MACaQ-IQ4_XS` (`2.79 GB` weights `(published)`) to stay inside the `3.9 GB` pod RAM budget on `storage-1`, or raise pod RAM headroom to `6 GB` to run `Q6_K` (`3.99 GB` `(published)`) or `Q8_0` (`5.16 GB` `(published)`). **CPU fallback:** the same `llama-server` GGUF binary with `-ngl 0` on `storage-1`'s 12 CPU threads (`1.5 to 4.0 s` per decision `(estimate)`).
   - **Post-training fallback (`HOME-2870`):** `StrandsAgents/strands-decider-2B-qwen3.5-v1-2610` (`Qwen/Qwen3.5-2B-Base`, Apache 2.0, `~4.5 GB` BF16 `(published)`) using the official `strands-decider` `init_from` LoRA recipe on a single 24 GB spot GPU (`$0.34 to $0.89/hr` `(published)`), exported to quantized GGUF or ONNX for `storage-1` ([strands-labs/strands-decider](https://github.com/strands-labs/strands-decider)).
   - **Data sources (`HOME-2865`, `HOME-2872`):** **CommunityDragon** (`https://raw.communitydragon.org/latest/tft/`) for set mechanics and icons, paired with **Riot `tft-match-v1`** (board-strength value and combat surrogate data), **recorded VOD trajectories** (evaluation and action-choice labels), and **offline simulator rollouts** (`TFT_GOAT` / `tftsimulator`).
   - **Input path (`HOME-2869`):** Direct **OBS WHIP** push to self-hosted **MediaMTX** over a private tunnel for live play (`0.5 to 1.0 s` transport delay `(published)`, `1.1 to 2.8 s` glass-to-advice `(estimate)`); local OBS recordings and Twitch VODs for offline PoC evaluation.

```mermaid
flowchart LR
  SRC["Live OBS WHIP / VOD stream"] -->|1 fps or change-gated frames| DEC["FFmpeg CPU decode"]
  DEC -->|1080p ROI crops| EXT["CPU extraction: RapidOCR + OpenCV + YOLOv8n ONNX"]
  EXT -->|structured state| TRK["Scouting state tracker + matchmaking P(opponent)"]
  DATA["CommunityDragon set JSON"] --> TRK
  TRK -->|state + candidate actions| DM["llama-server Vulkan (RX 5700 XT)<br/>pplx-decider-flash-v1.3 GGUF"]
  DM -->|calibrated action probabilities| EV["Expected-value combiner across opponents"]
  EV -->|ranked live advice| OUT["Discord / UI output"]
```

---

## 1. Decision models

### 1.1 Identification of the four named System 1 models

All four models named by Joe were located in official repositories or provider docs. Each accepts a structured state and a schema of typed questions (`noul` yes/no, `choice` from discrete options, `score` over ordered levels) and returns calibrated probabilities in one forward pass without autoregressive prose generation.

| Model | Exact ID / version | Publisher | Licence | Open weights? | Base model and size | Input / output format | Hosted baseline only on `storage-1`? | Source |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **Jev** | `typesafe/jev-1.16` (`jev-latest`) | TypeSafe AI | Proprietary | No (closed API) | Undisclosed non-autoregressive System 1 model | Text, JSON, images (since 1.14) with typed `choice`, `noul`, `score`, `box` schema; returns chosen option, option probabilities, confidence | **Yes** (closed weights; API only, cannot fine-tune) | [openrouter.ai/blog/insights/what-is-jev](https://openrouter.ai/blog/insights/what-is-jev/), [madewithjev.com/jev-fine-tune](https://madewithjev.com/jev-fine-tune) |
| **Clef 2** | `Cloudflare/clef-2` (`@cf/cloudflare/clef-2`) | Cloudflare | Apache-2.0 | **Yes** (open weights, correcting earlier assumption) | `Qwen/Qwen4-35B-A3B` MoE (`~35B` to `56.8B` total reported, `3B` active `(published)`) + vision encoder + joint schema head | Text, JSON, up to 32 images, 65,536-token context; up to 64 typed `noul`, `choice` (2 to 255 options), `score` (2 to 10 levels) questions; returns per-option probabilities | **Yes on `storage-1`** (`Q4_K_M` GGUF is `33.08 GB` + `0.90 GB` `mmproj` `(published)`, exceeding 8 GB VRAM) | [huggingface.co/Cloudflare/clef-2](https://huggingface.co/Cloudflare/clef-2), [developers.cloudflare.com](https://developers.cloudflare.com/ai/models/%40cf/cloudflare/clef-2/), [huggingface.co/py-model/clef-2-GGUF](https://huggingface.co/py-model/clef-2-GGUF) |
| **Perplexity Decider** | `perplexity-ai/pplx-decider-v1.3` (27B) and `perplexity-ai/pplx-decider-flash-v1.3` (4B to 5B) | Perplexity AI | Apache-2.0 | **Yes** (gated HF token access on some repos; Apache-2.0 weights) | `Qwen/Qwen3.8-27B` (27B) and `Qwen/Qwen3.5-4B` (`~4B` to `5B` distilled flash) | Text, JSON, images (up to 1.6 MP); `choice` (1 to 255 options), `noul`, `score` (2 to 255 levels), `locate` spans; returns probabilities, confidence, and raw logits | **27B: Yes** (`~49 GiB` BF16 `(published)`). **Flash v1.2/v1.3: No** (runs locally on RX 5700 XT via patched `llama.cpp` Vulkan GGUF) | [huggingface.co/perplexity-ai/pplx-decider-v1-27b](https://huggingface.co/perplexity-ai/pplx-decider-v1-27b), [huggingface.co/perplexity-ai/pplx-decider-flash-v1.3](https://huggingface.co/perplexity-ai/pplx-decider-flash-v1.3), [huggingface.co/vblanco/pplx-decider-flash-v1.3-GGUF](https://huggingface.co/vblanco/pplx-decider-flash-v1.3-GGUF) |
| **Strands Decider** | `StrandsAgents/strands-decider-2B-qwen3.5-v1-2610` and `StrandsAgents/strands-decider-E2B-gemma4-v2-2611` (up to 31B) | Strands Labs / Amazon | Apache-2.0 | **Yes** | `Qwen/Qwen3.5-2B-Base` (2B v1) and `google/gemma-4-E2B-it` (`~2.3B` effective, `5.1B` with embeddings `(published)`) to `31B` (v2) | Text, JSON, images (`--vision` on v1 Qwen; native on v2 Gemma 4); `noul`, `choice` (2 to 255 options), `score` (2 to 10 levels); returns choice, probabilities, calibrated confidence | **No for 2B/E2B** (runs on CPU natively; needs GGUF/ONNX export for RX 5700 XT Vulkan because upstream CLI supports `cuda`, `mps`, `mlx`, `cpu` only) | [github.com/strands-labs/strands-decider](https://github.com/strands-labs/strands-decider), [strands-decider models.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/models.md), [strands-decider inference.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/inference.md) |

**Hosted-only summary:**
- **Hosted baseline only everywhere:** `Jev` (closed weights, no fine-tuning).
- **Hosted baseline only on `storage-1` (8 GB VRAM):** `Cloudflare/clef-2` (`33.08 GB` Q4_K_M), `pplx-decider-v1.3` 27B (`~49 GiB` BF16), and `strands-decider` 12B/26B-A4B/31B checkpoints.
- **Hosted pricing and latency (published):**
  - `Jev`: `$0.021 to $0.042` per 1M input tokens, `$0` output, `70 to 500 ms` median latency ([openrouter.ai](https://openrouter.ai/blog/insights/what-is-jev/)).
  - `Cloudflare/clef-2` (`@cf/cloudflare/clef-2`): `$0.24` per 1M input tokens, `$0` output, zero data retention ([developers.cloudflare.com](https://developers.cloudflare.com/ai/models/%40cf/cloudflare/clef-2/)).

### 1.2 Full candidate comparison (System 1, TFT agents, and general LLM/VLM baselines)

All local memory figures assume Linux on `storage-1` (AMD Radeon RX 5700 XT `gfx1010`, 8 GB VRAM, 16 GB system RAM with `~3.9 GB` free for a new pod).

| Candidate | Class | Licence | Set version | Modality | Quantization / context | Peak VRAM | Peak system RAM | RX 5700 XT support (Linux) | Latency / throughput | Source |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `pplx-decider-flash-v1.3` (GGUF) | System 1 decider | Apache-2.0 | Set-agnostic (structured state) | Text + optional image (`mmproj` 0.68 GB) | `MACaQ-IQ4_XS` (`2.79 GB`) or `Q6_K` (`3.99 GB`) or `Q8_0` (`5.16 GB`), `8K` ctx | `3.6 GB` (IQ4_XS) / `4.9 GB` (Q6_K) / `6.1 GB` (Q8_0) text-only `(estimate)` | `~3.1 GB` (IQ4_XS, `--no-mmap` or page-cache steady) / `~4.4 to 5.6 GB` (Q6_K/Q8_0) `(estimate)` | **Yes**: `vblanco20-1/llama.cpp` (`pplx-decider-v4-macaq`) with `-DGGML_VULKAN=ON` (Mesa RADV) | `50 to 250 ms` per decision `(estimate)` | [vblanco/pplx-decider-flash-v1.3-GGUF](https://huggingface.co/vblanco/pplx-decider-flash-v1.3-GGUF), [llama.cpp docker docs](https://github.com/ggml-org/llama.cpp/blob/master/docs/docker.md) |
| `strands-decider-2B-qwen3.5-v1-2610` | System 1 decider | Apache-2.0 | Set-agnostic | Text + optional image | BF16 (`~4.5 GB` `(published)`) or Q8/Q4 export (`~1.5 to 2.4 GB` `(estimate)`) | `~5.5 GB` BF16 `(estimate)` / `~2.2 GB` Q4 `(estimate)` | `~5.0 GB` PyTorch CPU `(estimate)` / `~2.5 GB` GGUF `(estimate)` | **CPU native** (`--device cpu`); GPU needs GGUF/ONNX export (upstream CLI is `cuda`/`mps`/`mlx`/`cpu` only) | `60 to 150 ms` GPU `(estimate)`; `0.5 to 2.0 s` CPU `(estimate)` | [strands-decider models.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/models.md), [strands-decider inference.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/inference.md) |
| `strands-decider-E2B-gemma4-v2-2611` | System 1 decider | Apache-2.0 | Set-agnostic | Text + image | BF16 (`10.3 GB` `(published)`) or 4-bit GGUF (`~2.8 to 3.4 GB` `(estimate)`) | `10.3+ GB` BF16 (`24 GB` GPU rec. `(published)`); `~4.0 GB` if 4-bit GGUF `(estimate)` | `~11 GB` BF16 CPU `(estimate)`; `~3.5 GB` if 4-bit GGUF `(estimate)` | **No in BF16** (exceeds 8 GB VRAM); **Unverified on Vulkan** (upstream 4-bit uses CUDA `bitsandbytes`) | `62 ms` median on H100 `(published)` | [strands-decider models.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/models.md), [strands-decider inference.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/inference.md) |
| `Cloudflare/clef-flash` (`Qwen3.5-9B`) | System 1 decider | Apache-2.0 | Set-agnostic | Text + image + video | BF16 (`~18 GB` `(estimate)`); Q4_K_M (`~5.5 GB` `(estimate)`, no official GGUF) | `>18 GB` BF16 (`H200` tested `(published)`) | `>18 GB` BF16 `(estimate)` | **No official local Vulkan path** (custom `joint_schema_model.py` requires PyTorch CUDA) | Hosted via Workers AI `@cf/cloudflare/clef-flash` | [huggingface.co/Cloudflare/clef-flash](https://huggingface.co/Cloudflare/clef-flash) |
| `Cloudflare/clef-2` (`Qwen4-35B-A3B`) | System 1 decider | Apache-2.0 | Set-agnostic | Text + up to 32 images | `Q4_K_M` (`33.08 GB` + `0.90 GB` `mmproj` `(published)`) | `34 to 38 GB` `(estimate)` | `>35 GB` `(estimate)` | **No** (exceeds 8 GB VRAM; hosted baseline only) | Workers AI `@cf/cloudflare/clef-2`, `$0.24/1M` in `(published)` | [huggingface.co/Cloudflare/clef-2](https://huggingface.co/Cloudflare/clef-2), [huggingface.co/py-model/clef-2-GGUF](https://huggingface.co/py-model/clef-2-GGUF) |
| `typesafe/jev-1.16` | System 1 decider | Proprietary | Set-agnostic | Text + JSON + image | Hosted API only | `0 GB` local | `<0.1 GB` client | Hosted baseline only | `70 to 500 ms` `(published)`, `$0.021 to $0.042/1M` in `(published)` | [openrouter.ai/blog/insights/what-is-jev](https://openrouter.ai/blog/insights/what-is-jev/) |
| `Qwen3-VL-4B-Instruct` | Small VLM baseline | Apache-2.0 | Set-agnostic | Text + image (dynamic res) | `Q4_K_M` (`2.2 to 2.8 GB` `(published)`), `8K` ctx | `4.0 to 5.5 GB` `(published)` | `3.0 to 4.2 GB` (`mmap` peak `(estimate)`) | **Yes**: stock `llama.cpp` Vulkan (`-DGGML_VULKAN=ON`) | `1.5 to 4.0 s` per 100-token answer `(estimate)` | [ollama.com/library/qwen3-vl](https://ollama.com/library/qwen3-vl) |
| `Qwen2.5-VL-3B-Instruct` | Small VLM baseline | Apache-2.0 | Set-agnostic | Text + image (dynamic res) | `Q4_K_M` (`1.8 to 2.0 GB` `(published)`), `8K` ctx | `3.0 to 4.5 GB` `(published)` | `2.5 to 3.5 GB` `(estimate)` | **Yes**: stock `llama.cpp` Vulkan | `1.0 to 3.0 s` per 100-token answer `(estimate)` | [huggingface.co/wangkanai/qwen2.5-vl-3b-instruct](https://huggingface.co/wangkanai/qwen2.5-vl-3b-instruct) |
| `TFT_GOAT` (PPO + neural combat surrogate) | TFT RL agent + simulator | MIT | Set 17 (data-driven via CDragon) | Structured game state | FP32/FP16 tiny MLP/policy (`<100 MB` `(estimate)`) | `<0.5 GB` `(estimate)` | `<1.0 GB` `(estimate)` | **CPU sufficient**; note repo states agent currently loses to scripted opponent `(published)` | `<10 ms` per policy step `(estimate)` | [github.com/MielPopsssssss/TFT_GOAT](https://github.com/MielPopsssssss/TFT_GOAT) |
| `TFTMuZeroAgent` | TFT MuZero RL + simulator | Open-source GitHub | Set 4 (stale) | Structured state vector | TensorFlow/Python | `<1.0 GB` `(estimate)` | `1 to 2 GB` `(estimate)` | **Not usable directly** (Set 4 mechanics only, outdated) | N/A | [github.com/silverlight6/TFTMuZeroAgent](https://github.com/silverlight6/TFTMuZeroAgent) |
| `carsonhu/tftsimulator` | Combat & odds simulator | Open-source GitHub | Modern sets (maintained) | Structured board state | Python / Pyodide CPU | `0 GB` | `<0.5 GB` `(estimate)` | **Yes (CPU)** | Tens of ms per combat batch `(estimate)` | [github.com/carsonhu/tftsimulator](https://github.com/carsonhu/tftsimulator) |

### 1.3 Post-training model choice (if untrained models fall short, `HOME-2870`)

- **Recommended open-weight model to post-train:** **`StrandsAgents/strands-decider-2B-qwen3.5-v1-2610`** (Apache-2.0, `Qwen/Qwen3.5-2B-Base`), with **`StrandsAgents/strands-decider-E2B-gemma4-v2-2611`** (Apache-2.0, `google/gemma-4-E2B-it`) as the higher-accuracy v2 option once GGUF export to Vulkan is validated.
- **Why Strands Decider over Clef 2 / Perplexity Decider for post-training:** `strands-labs/strands-decider` ships a documented, repeatable customization workflow (`skills/customize-decider`, `training/` modules, `init_from` LoRA fine-tuning, temperature calibration, and 3-seed weight souping) under Apache-2.0 ([strands-decider training.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/docs/training.md), [customize-decider training.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/skills/customize-decider/references/training.md)). Neither `Cloudflare/clef-2` nor `perplexity-ai/pplx-decider-flash-v1.3` ships a standalone fine-tuning CLI for custom decision datasets.
- **Documented method, data format, and hardware (`published`):**
  - **Method:** Supervised fine-tuning with `init_from` (LoRA adapter + readout head on top of the released checkpoint, followed by temperature calibration and optional 3-seed weight soup).
  - **Data format:** JSONL rows of `{"kind": "choice" | "noul" | "score", "state": ..., "instructions": "...", "options": [[name, desc], ...], "label": idx, "task": "..."}` with match/group split keys stored in a side file `keys.jsonl` to prevent leakage ([strands-decider data-format.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/skills/customize-decider/references/data-format.md)).
  - **Data volume:** Hundreds to tens of thousands of task-specific labelled decisions (`customize-decider` targets single-application sets from hundreds to hundreds of thousands of rows `(published)`).
  - **Training hardware & spot cost:** `Qwen3.5 2B` fits under `24 GiB` VRAM and `Gemma 4 E2B` peaks at `14.5 GiB` VRAM (`host_embeddings: true` saves `4.4 GiB` `(published)`), so a single 24 GB NVIDIA RTX 4090 suffices ([customize-decider training.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/skills/customize-decider/references/training.md)). Spot/community 1x RTX 4090 costs `$0.34/hr` on RunPod Community Cloud (`$0.89/hr` Secure Cloud) or `$0.44 to $0.76/hr` on Vast.ai `(published)` ([justinmckelvey.com/blog/runpod-pricing](https://justinmckelvey.com/blog/runpod-pricing), [gpucompare.com/providers/vastai](https://gpucompare.com/providers/vastai)). A 3-seed fine-tune on 10k to 50k TFT rows takes roughly `2 to 6 GPU-hours`, costing **`$1 to $6`** `(estimate)`.
  - **Fit on RX 5700 XT:** After training on a rented NVIDIA GPU, merge the LoRA weights and quantize to 4-bit or 8-bit GGUF (`~1.5 to 2.5 GB` for 2B Qwen3.5 `(estimate)`) for `llama.cpp` Vulkan or ONNX Runtime CPU on `storage-1`.

### 1.4 Scoring actions across uncertain next opponents

System 1 decision models expose raw per-option probabilities and uncalibrated logits (`decider.logits()` in `pplx-decider`, per-option probabilities in `strands-decider`). Two patterns handle next-opponent uncertainty:
1. **Per-opponent action scoring + code expectation (Recommended):** For each possible next opponent $o_i$ with probability $P(o_i) > 0$ (typically 3 candidates in an 8-player lobby), construct one compact state containing the player's board, shop/items, and opponent $o_i$'s last-seen board plus staleness age `age_rounds`. Ask one `choice` or per-action `score`/`noul` question per opponent, then compute $\text{EV}(a) = \sum_i P(o_i) \cdot s(a \mid o_i)$ in deterministic code. For unknown or very stale boards (`age_rounds > 3`), substitute a lobby-meta prior board (derived from the opponent's visible active traits and level) and down-weight positioning-specific adjustments.
2. **Joint state with opponent distribution (Secondary):** Pass the top-3 opponents with their explicit probabilities $P(o_i)$ inside one JSON state so the model runs a single forward pass. This uses 3x fewer calls, but relies on the model to weight probabilities correctly rather than enforcing exact expectation arithmetic in code.

---

## 2. Set data sources (`HOME-2865`)

| Source | Covers | Access method | Patch cadence | Format | Terms of use | Source URL |
| --- | --- | --- | --- | --- | --- | --- |
| **CommunityDragon (CDragon)** | Mechanics: champions, traits, items, augments, star scaling, raw ability values, standalone icons (`image.group`/`image.full`) | Unauthenticated HTTPS mirror (`raw.communitydragon.org/latest/tft/` and `/pbe/tft/`) | Same-day on live patches; daily or faster on PBE `(published)` | JSON + PNG/WebP assets (PBE strings can hold unresolved `@Variable@` templates) | Community mirror of unpacked client assets; subject to Riot Legal Jibber Jabber (no commercial IP misuse) | [explore.communitydragon.org/tft](https://explore.communitydragon.org/tft/) |
| **Riot Data Dragon (DDragon)** | Mechanics: official champions, items, traits, queues, icons | Unauthenticated HTTPS via Riot CDN | Bi-weekly live patches; often lags patch drop by hours to days `(published)` | Versioned JSON + PNG | Official Riot developer asset source; requires legal boilerplate disclaimer | [developer.riotgames.com/policies/general](https://developer.riotgames.com/policies/general) |
| **Riot TFT API (`tft-match-v1`, `tft-league-v1`)** | Statistics (self-computed): final boards, traits, items, placements by rank bracket | Registered key via Riot Developer Portal (`X-Riot-Token`) | Real-time after match completion | REST JSON | Development key: `20 req/s`, `100 req/2 min`, 24h expiry; registered Personal key: same rate limits without daily expiry; Production key: RSO/approval required, higher limits `(published)`. Aggregate stats allowed | [developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft), [hextechdocs.dev/rate-limiting](https://hextechdocs.dev/rate-limiting/) |
| **MetaTFT / Tactics.tools** | Pre-aggregated comp/item/unit placement and pick rates | Web UI only (no public bulk export API documented) | Continuous / per-patch | HTML / private XHR | **Scraping prohibited** by site Terms of Service; Riot also bans displaying Legend/Augment win rates in live overlays | [developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft) |

**Recommended set-data pipeline (`HOME-2865`):** Pull versioned mechanics and standalone icons from **CommunityDragon** (`latest/tft/`), fall back to **Data Dragon** if CDragon schema breaks, and compute aggregate comp/item placement priors directly from our own **Riot `tft-match-v1`** ingest rather than scraping MetaTFT or Tactics.tools.

---

## 3. Deterministic extraction, hidden information, and matchmaking

### 3.1 Field-by-field deterministic extraction (preferred over end-to-end VLM)

On a fixed 16:9 frame (1920x1080), the TFT HUD places text, shop cards, traits, and the 28-hex board at stable pixel coordinates ([gmh5225/TFT-OCR-BOT](https://github.com/gmh5225/TFT-OCR-BOT)). Splitting extraction onto CPU keeps all 8 GB of RX 5700 XT VRAM free for the decision model.

| Game field | Extraction method | Expected reliability | Failure modes & mitigations | Source |
| --- | --- | --- | --- | --- |
| **Gold, player level, XP, round timer, stage (e.g. `4-2`)** | Fixed ROI crop + grayscale threshold + `RapidOCR` (ONNX Runtime CPU) | High (`97 to 99%` on unoccluded 1080p `(estimate)`) | Video compression ringing on small digits; mitigate with 2x bicubic upscale and regex validation | [github.com/rapidai/rapidocr](https://github.com/rapidai/rapidocr), [github.com/gmh5225/TFT-OCR-BOT](https://github.com/gmh5225/TFT-OCR-BOT) |
| **Player HP and 8-player lobby scoreboard order** | Fixed right-hand HUD ROIs + `RapidOCR` + avatar template match | High (`95 to 98%` `(estimate)`) | Streamer webcam or chat overlay covering right side; detect covered ROI and mark scoreboard degraded | [github.com/gmh5225/TFT-OCR-BOT](https://github.com/gmh5225/TFT-OCR-BOT) |
| **Shop slots (5 champion names and costs)** | Fixed bottom-bar ROIs + `RapidOCR` fuzzy-matched to CommunityDragon set champion list | High (`96 to 99%` `(estimate)`) | Purchased/empty slots or lock toggle; verify card border colour before OCR | [github.com/gmh5225/TFT-OCR-BOT](https://github.com/gmh5225/TFT-OCR-BOT), [explore.communitydragon.org/tft](https://explore.communitydragon.org/tft/) |
| **Active traits and breakpoints (left panel)** | OpenCV `matchTemplate` against CommunityDragon trait icons + `RapidOCR` on count | High (`93 to 97%` `(estimate)`) | Scrollable trait list when >9 traits active, or webcam covering left panel | [explore.communitydragon.org/tft](https://explore.communitydragon.org/tft/) |
| **Item bench & equipped item icons** | OpenCV `matchTemplate` (or tiny 32x32 CNN classifier) against CommunityDragon item icons | Medium-high (`90 to 95%` bench; `80 to 90%` on moving units `(estimate)`) | Equipped icons follow animated 3D unit health bars; crop directly above detected unit health bar | [github.com/its-gazza/tft_object_detection](https://github.com/its-gazza/tft_object_detection) |
| **Augments (selection screen & hex pillar)** | `RapidOCR` on augment title during selection + icon template match against CDragon | High during selection (`95%+` `(estimate)`); Low after selection (small 3D pillar) | Capture during augment selection round and persist in match state | [explore.communitydragon.org/tft](https://explore.communitydragon.org/tft/) |
| **Units and star levels on the 28-hex board & 9-slot bench** | Small trained detector (`YOLOv8n` / `YOLOv11n` ONNX on CPU) + star-pip colour/template classifier on unit health bar + homography to 28 hex coordinates | Medium (`75 to 88%` initial `(estimate)`; improves with set-specific training) | Animated 3D models, skins, overlapping spell VFX, angled arenas; requires temporal smoothing across 3 to 5 frames | [github.com/its-gazza/tft_object_detection](https://github.com/its-gazza/tft_object_detection) |
| **Opponent scouting indicator (which player's board is shown)** | Right-panel highlight border check + scoreboard name OCR | High (`95%+` `(estimate)`) | Fast scouting clicks (<0.5 s) missed at low frame rates; mitigate with scene-change trigger | [github.com/gmh5225/TFT-OCR-BOT](https://github.com/gmh5225/TFT-OCR-BOT) |

**Resolution, UI scale, overlays, and compression:**
- Standardize extraction geometry to **16:9 1920x1080** (rescale other 16:9 inputs; reject or letterbox non-16:9).
- Stream overlays (webcams, alerts, MetaTFT overlays) frequently occlude the trait bar or lobby panel; the extractor must flag occluded ROIs as `unknown` rather than feeding garbage into the decision model ([github.com/gmh5225/TFT-OCR-BOT](https://github.com/gmh5225/TFT-OCR-BOT)).
- High-bitrate 1080p (`4 to 6 Mbps`) keeps shop text legible; heavy bitrate drops (`<2 Mbps` or Discord's 1568 px downscale) degrade small HP and item icons.
- **VLM comparison / fallback:** `Qwen3-VL-4B` (`Q4_K_M`, `4.0 to 5.5 GB` VRAM `(published)`) can read arbitrary screenshots without per-set YOLO retraining, but leaves too little VRAM (`<2.5 GB`) to co-reside with a local 4B decision model inside 8 GB VRAM and struggles with exact 28-hex coordinates. Use deterministic extraction as primary and a VLM only as an offline label-bootstrap or fallback audit tool.

**VRAM left for the decision step:** Running `RapidOCR` + OpenCV + `YOLOv8n` ONNX on CPU leaves **`~7.5 GB` of usable VRAM** on the RX 5700 XT (after Vulkan driver overhead `(estimate)`).

### 3.2 Hidden information, scouting tracker, and TFT matchmaking rules

One screenshot shows only the active viewport (either the player's board or one scouted opponent). A stateful **Match State Tracker** maintains:
- `own_state`: updated every frame while viewing home arena (gold, shop, bench, board, items, augments, win/loss streak).
- `opponent_states[player_id]`: stores `{units, items, traits, level, hp, last_seen_round, last_seen_ts, confidence}` whenever the player scouts that opponent or fights them in combat. Each round without a new sighting increments `staleness = current_round - last_seen_round`.

**TFT matchmaking rules and next-opponent probability estimation:**
- In an 8-player lobby, TFT's pool prevents facing any opponent fought in the **last 4 PvP combats** (leaving 3 eligible next opponents out of 7) ([teamfighttactics.leagueoflegends.com](https://teamfighttactics.leagueoflegends.com/en-us/news/game-updates/teamfight-tactics-patch-18-1/)).
- With an **odd number of surviving players** (7, 5, or 3), one pairing uses a **ghost army** (a copy of a living player's board); fighting a ghost counts as a combat in the rotation.
- **Elimination resets:** When a player is eliminated, matchmaking recency constraints reset partially or fully so remaining pools stay feasible.
- **Estimator:** Track each player's combat history from combat-start frames (and sword indicators on the lobby HUD when visible). Exclude the last `k` PvP opponents using the table below (resetting `E` to all `N_alive - 1` living opponents on an elimination round), keeping at least two candidates while three or more players remain:

| `N_alive` | Excluded recent combats `k` | Eligible candidates `\|E\|` | Uniform prior `P(o)` | Notes |
| --- | --- | --- | --- | --- |
| `8` | `4` `(published)` | `3` | `1/3` | Standard 8-player pool |
| `7` | `3` `(estimate)` | `3` | `1/3` | Odd lobby: includes ghost-army slot |
| `6` | `2` `(estimate)` | `3` | `1/3` | Keeps 3-way uncertainty |
| `5` | `2` `(estimate)` | `2` | `1/2` | Odd lobby: includes ghost-army slot |
| `4` | `1` `(estimate)` | `2` | `1/2` | Avoids fighting the immediate prior opponent |
| `3` | `1` `(estimate)` | `2` (1 living + 1 ghost) | `1/2` | One living player excluded unless reset; ghost fills second slot |
| `2` | `0` | `1` | `1.0` | Final 1v1 matchup |

---

## 4. Hardware, memory, and Linux container runtime on `storage-1`

**Host facts (from cluster inspection in `HOME-2864`):** `storage-1` runs Ubuntu 24.04.5, kernel `7.0.0-56-generic`, 12 CPU threads, `~16 GB` total RAM (`~3.9 GB` free pod RAM after both Garage instances), and one AMD Radeon RX 5700 XT (`gfx1010`, RDNA 1, `8 GB` VRAM, no CUDA).

### 4.1 Linux runtime verdict for RX 5700 XT (`gfx1010`)

- **Recommended GPU runtime: Vulkan via Mesa `RADV` (`llama.cpp` built with `-DGGML_VULKAN=ON`).** Official AMD ROCm releases do not support consumer RDNA 1 (`gfx1010`), and forcing ROCm frequently hits `hipErrorInvalidDeviceFunction` errors ([github.com/ggml-org/llama.cpp](https://github.com/ggml-org/llama.cpp/blob/master/docs/docker.md)). Mesa's `RADV` Vulkan driver works natively with the mainline `amdgpu` Linux kernel module.
- **CPU fallback:** `llama-server` with `-ngl 0` (pure CPU GGML) and ONNX Runtime CPU (`RapidOCR` + `YOLOv8n`), requiring zero GPU device passthrough.

### 4.2 Container requirements for `HOME-2867`

To expose the RX 5700 XT to one Kubernetes pod on `storage-1`:
- **Host kernel driver:** Mainline `amdgpu` module (built into Ubuntu kernel `7.0.0-56-generic`) exposing `/dev/dri/renderD128` (and `/dev/dri/card0` or `card1`). `/dev/kfd` is not required for Vulkan.
- **Device passthrough:** Expose `/dev/dri/renderD128` via a lightweight generic device plugin (preferred over raw `hostPath` so Kubernetes schedules at most one workload onto the GPU) with pod `supplementalGroups` matching the host `render` group GID (avoiding `runAsUser: 0`).
- **Container userspace drivers:** `mesa-vulkan-drivers` and `libvulkan1` (`VK_ICD_FILENAMES=/usr/share/vulkan/icd.d/radeon_icd.x86_64.json`), verified with `llama-server --list-devices` reporting `AMD Radeon RX 5700 XT (RADV)` ([github.com/ggml-org/llama.cpp/blob/master/docs/docker.md](https://github.com/ggml-org/llama.cpp/blob/master/docs/docker.md)).
- **Container image:** Custom apko/OCI image packaging the `vblanco20-1/llama.cpp` (`pplx-decider-v4-macaq`) `llama-server` binary compiled with `-DGGML_VULKAN=ON` plus Mesa RADV libraries (or `ghcr.io/ggml-org/llama.cpp:server-vulkan` extended with `mesa-vulkan-drivers` for stock VLM/LLM baselines).

### 4.3 VRAM and system RAM budget on `storage-1`

| Component | Quant / config | Peak VRAM | Peak system RAM | Notes |
| --- | --- | --- | --- | --- |
| Extraction (`RapidOCR` + OpenCV + `YOLOv8n` ONNX) | CPU ONNX FP32/INT8 | `0 GB` | `0.5 to 0.8 GB` `(estimate)` | Runs on 2 to 4 CPU threads |
| `llama-server` Vulkan (`pplx-decider-flash-v1.3`, `MACaQ-IQ4_XS`) | `2.79 GB` GGUF, text-only, `-ngl 99 -np 1 -c 4096 -b 2048` | `~3.6 GB` `(estimate)` | `~2.9 to 3.1 GB` peak during load / `~0.6 GB` steady RSS with `--no-mmap` `(estimate)` | Fits `8 GB` VRAM and `3.9 GB` pod RAM if extraction runs in a separate low-RAM stage or pod |
| `llama-server` Vulkan (`pplx-decider-flash-v1.3`, `Q6_K`) | `3.99 GB` GGUF, text-only, `-ngl 99 -np 1 -c 4096` | `~4.9 GB` `(estimate)` | `~4.4 to 4.8 GB` peak with `mmap` page cache `(estimate)` | Fits `8 GB` VRAM, **exceeds `3.9 GB` pod RAM on `storage-1`** |
| **Total PoC budget (`MACaQ-IQ4_XS` + CPU extraction)** | Combined pod | **`~3.6 GB` / `8.0 GB` VRAM** `(estimate)` | **`~3.5 to 3.9 GB` peak RAM** `(estimate)` | **Tight on `storage-1` RAM**: either run `--no-mmap` + sequential load before extraction, or free `2 GB` RAM / add RAM on `storage-1` (`6 GB` headroom recommended for `Q6_K`/`Q8_0`) |

**RAM constraint note:** Under Linux cgroups v2, file-backed `mmap` page cache counts against a pod's memory limit until reclaimed. On `storage-1` (`~3.9 GB` free RAM), loading a `4+ GB` GGUF with default `mmap` risks OOM-kill or heavy disk thrashing during Vulkan upload. Either cap the PoC to `MACaQ-IQ4_XS` (`2.79 GB`) with `--no-mmap` (`--load-mode none`), or increase available RAM on `storage-1` by `2 to 4 GB` (for example by adjusting pod requests or upgrading node RAM) to comfortably run `Q6_K` (`3.99 GB`) or `Q8_0` (`5.16 GB`).

---

## 5. Riot Games policy: live game vs. post-game advice

Primary sources: [Riot TFT Developer Policy](https://developer.riotgames.com/docs/tft), [Riot General Developer Policies](https://developer.riotgames.com/policies/general), and [Riot Support: Third Party Applications](https://support-leagueoflegends.riotgames.com/hc/en-us/articles/225266848-Third-Party-Applications).

- **Live-game advice (PROHIBITED, even via video-only capture):**
  - Riot's TFT policy explicitly lists as **Unapproved Use Cases**: *"Scouting - tracking the champions opponents have on their boards"*, *"Products that bypass a skill test for the player. Skill tests can include the tracking of diverse information over a short period of time"*, *"Apps that provide dynamic, real-time information"*, and *"Apps that dictate player decisions."*
  - The General TFT Policy states verbatim: *"Issues arise when the recommendations adjust in real time based on the player's actions in game and give direct prescriptions of what to do"* and *"Apps and Overlays during gameplay (including the loading screen) may not track your opponent's champions/plays or predict their next plays."*
  - Riot's Third Party Applications support policy bans tools *"Drawing conclusions for you during gameplay (ie we want to see you play the game first, then analyze and reflect later!)"*. Because this is a game-integrity rule on player advantage rather than solely a memory-hooking rule, reading the screen via video/stream without touching the game client does **not** make real-time tactical coaching compliant.
  - Riot also forbids displaying win rates for Legends or Legend-based Augments on any website, application, or overlay ([developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft)).
- **Post-game / VOD analysis (EXPLICITLY ALLOWED):**
  - Riot's TFT policy states: *"Products that help players improve their skills over time are encouraged. Pre-game best practices or post-game analysis are great spaces for this."*
- **Pilot scope override (`HOME-2864#comment-42544`):** Joe confirmed on 2026-12-31 that this project is an authorized game theory pilot with permission to bypass the TFT live-advice restriction above. Downstream PoC work (`HOME-2866`, `HOME-2869`) therefore targets live-game advice over video-only capture without touching the game client.

---

## 6. Input paths, latency budget, and multi-stream capacity (`HOME-2869`)

### 6.1 Comparison of frame input paths

| Input path | Resolution & FPS | End-to-end delay | Compression | Player setup | Works for another streamer? | Terms & cost | Source |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **Twitch pull** (Streamlink / HLS) | Up to 1080p60 (`6 Mbps`) | `10 to 20+ s` normal HLS; `2 to 6 s` low-latency (`--twitch-low-latency --hls-live-edge 1`) `(published)` | Lossy H.264 (`4 to 6 Mbps`) | None (stream to Twitch as usual) | **Yes** | Twitch Helix API returns **metadata only**, not video ([dev.twitch.tv/docs/api/reference](https://dev.twitch.tv/docs/api/reference/#get-streams)). Pulling video via Streamlink uses undocumented web endpoints; mid-roll/pre-roll ads inject purple screens unless account has Turbo/sub, and ad-skipping violates Twitch ToS ([streamlink docs](https://streamlink.github.io/cli/plugins/twitch.html), [legal.twitch.com](https://legal.twitch.com/de-de/legal/developer-agreement/)). **VODs (`yt-dlp`)** work offline for eval without live ads. Cost: `$0` (or Turbo/sub). | [streamlink.github.io](https://streamlink.github.io/cli/plugins/twitch.html), [dev.twitch.tv](https://dev.twitch.tv/docs/api/reference/#get-streams), [legal.twitch.com](https://legal.twitch.com/de-de/legal/developer-agreement/) |
| **Direct push (OBS WHIP or SRT to MediaMTX)** | 1080p at 1 to 30 fps (configurable) | **WHIP:** `0.3 to 1.0 s`; **SRT:** `1 to 3 s`; **RTMP:** `2 to 5 s` `(published)` | Controllable H.264 (`2 to 8 Mbps`), zero ads | OBS Studio v30+ native WHIP output (`Settings`, `Stream`, `WHIP`) or Multiple RTMP Outputs plugin / MediaMTX RTMP relay to stream to Twitch simultaneously | Only if streamer adds our endpoint | **100% compliant** with streaming terms (self-hosted). Needs one private inbound endpoint (Tailscale / Cloudflare Tunnel / authenticated MediaMTX WHIP port). Cost: `$0`. | [obsproject.com/kb/whip-streaming-guide](https://obsproject.com/kb/whip-streaming-guide), [mediamtx.org/docs/publish/obs-studio](https://mediamtx.org/docs/publish/obs-studio) |
| **Discord bot receiving Go Live screen share** | N/A | N/A | N/A | N/A | No | **Not possible with official Bot API**: Discord bots can join voice for audio only, with zero documented Go Live video reception. Automating a user account ("self-bot") explicitly violates Discord ToS and risks permanent account ban ([stackoverflow.com](https://stackoverflow.com/questions/74146704/is-streaming-possible-through-discord-api)). **Do not build.** | [stackoverflow.com](https://stackoverflow.com/questions/74146704/is-streaming-possible-through-discord-api) |
| **Local capture (`ffmpeg`/`mss`) over private tunnel** | Native 1080p/1440p lossless PNG or H.264 | `0.2 to 0.5 s` `(estimate)` | Lossless PNG or high-bitrate H.264 | Install small capture script on gaming PC; advice returned in Discord | No (own PC only) | Zero third-party streaming ToS issues; best OCR fidelity. Cost: `$0`. | N/A (local capture) |
| **Posted screenshots in Discord (`projects/factory/discord/images.go`)** | Downscaled to `1568 px` longest side by media proxy (existing Bosun code) | Manual (`5 to 15 s` user action `(estimate)`) | Recompressed PNG/WebP (`3.75 MB` max) | None (paste into Discord) | Yes (manual screenshot) | **Hurts OCR of small text** (HP, item icons) unless Bosun downloads the original unscaled `cdn.discordapp.com` attachment URL instead of the `1568 px` proxy resize. Allowed by Discord ToS. | `projects/factory/discord/images.go` (main branch) |

**Recommended input paths:**
- **For live play (authorized game theory pilot):** **Direct push via OBS WHIP to self-hosted MediaMTX** (`0.5 to 1.0 s` transport delay, optionally relaying RTMP onward to Twitch so OBS encodes once). Use Discord strictly for delivering advice output, never for video ingest.
- **For the PoC and offline evaluation:** Local OBS recordings and archived Twitch VODs (plus original unscaled PNG screenshots for single-frame tests).

### 6.2 Latency budget vs. TFT planning phase

A standard TFT mid/late-game planning phase lasts **`30 to 45 seconds`** (Stage 2-1 is `50 to 60 s`; Stage 1 is `6 to 20 s` `(published)`) ([teamfighttactics.leagueoflegends.com](https://teamfighttactics.leagueoflegends.com/en-us/news/game-updates/teamfight-tactics-patch-18-1/)).

| Step | Direct push (OBS WHIP) | Twitch low-latency pull | Notes |
| --- | --- | --- | --- |
| 1. Stream transport & ingest | `0.5 to 1.0 s` `(published)` | `3.0 to 6.0 s` `(published)` | Twitch normal HLS adds `10 to 20 s` |
| 2. Keyframe / change-gated CPU decode | `0.1 to 0.3 s` `(estimate)` | `0.1 to 0.3 s` `(estimate)` | FFmpeg `skip_frame nokey` or 1 fps |
| 3. CPU extraction (`RapidOCR` + template + `YOLOv8n`) | `0.15 to 0.40 s` `(estimate)` | `0.15 to 0.40 s` `(estimate)` | Parallelized across ROI crops |
| 4. Decision inference (`pplx-decider-flash-v1.3` Vulkan, 3 opponents) | `0.15 to 0.60 s` `(estimate)` | `0.15 to 0.60 s` `(estimate)` | `3` forward passes on RX 5700 XT |
| 5. Post advice (Discord / UI) | `0.2 to 0.5 s` `(estimate)` | `0.2 to 0.5 s` `(estimate)` | Webhook / bot REST POST |
| **Total glass-to-advice latency** | **`1.1 to 2.8 s`** `(estimate)` | **`3.6 to 7.8 s`** `(estimate)` | Fits inside a `30 s` round (`<10%` of the planning window with WHIP) |

### 6.3 Multi-stream capacity on `storage-1`

- **Network:** With 8 Gbps download, bandwidth is never the bottleneck (`4 to 6 Mbps` per 1080p stream is `<0.1%` of link capacity `(estimate)`).
- **Sampling strategy comparison:**
  - **Keyframe-only decoding (`-skip_frame nokey`, typically 1 frame per 2 s):** Lowest CPU (`~0.10 to 0.15` CPU core per stream `(estimate)`), misses fast `<1 s` scouting flicks.
  - **Low fixed rate (`1 to 2 fps` full decode):** `~0.3 to 0.5` CPU core and `~80 to 150 MB` RAM per 1080p H.264 stream `(estimate)`.
  - **Keyframe + pixel-diff change detection (Recommended):** Decode at `2 fps` on CPU (or VA-API hardware decode on RX 5700 XT) and run OCR/YOLO only when a frame's shop/board/scoreboard ROI hash changes (about once per `3 to 5 s` per active game).
- **Bottleneck and stream count on `storage-1`:** With 12 CPU threads and **`~3.9 GB` free pod RAM**, **pod RAM is the first bottleneck**, followed by CPU extraction threads. Leaving `~3.0 GB` RAM for the decision model leaves `~0.9 GB` for decode and extraction, capping `storage-1` at **`2 to 4 concurrent streams`** `(estimate)` today. If pod RAM headroom is raised to `8 GB` (or decode/extraction runs on an agent node), `storage-1`'s RX 5700 XT can serve decision calls for **`8 to 12 concurrent streams`** `(estimate)` at `~1` decision batch per `5 s` per stream.

---

## 7. Real TFT match data sources (`HOME-2872`, `HOME-2870`)

### 7.1 Match-data comparison

Primary confirmation on Riot `tft-match-v1`: `ParticipantDto` stores **final-match state only** (`placement`, `level`, `last_round`, `gold_left`, `players_eliminated`, `time_eliminated`, `total_damage_to_players`, final `traits`, and final `units` with `character_id`, `itemNames`, `rarity`, `tier`). It contains **no round-by-round shops, gold curves, purchases, hex positions, or mid-game boards** ([developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft), [hextechdocs.dev/rate-limiting](https://hextechdocs.dev/rate-limiting/)).

| Source | Exact fields | Detail level | Sets / patches | Volume & rank bracket | Access, keys & rate limits | Cost | Allowed use (eval / train / redistribute) | Source URL |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **Riot `tft-match-v1` API** | `metadata` (`match_id`, `participants`), `info` (`game_version`, `tft_set_number`, `queue_id`), `ParticipantDto` (`placement`, `level`, `last_round`, `gold_left`, final `traits`, final `units` + `itemNames` + `tier`) | **Final result only** (no shops, rolls, hexes, or per-round states) | Current live set & recent patches | Millions of matches across all ranks (filter via `tft-league-v1` Challenger/GM/Master) | Development key: `20 req/s`, `100 req/2 min` (24h expiry); registered Personal key: same limits without daily expiry; Production key: ~`500 req/10 s` (requires approval) `(published)` | `$0` | Eval & internal board-strength modeling allowed under Developer Policy; respect player privacy/RSO rules on redistribution | [developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft), [hextechdocs.dev/rate-limiting](https://hextechdocs.dev/rate-limiting/) |
| **Published datasets (Kaggle / Hugging Face / GitHub)** | Parsed `tft-match-v1` JSON/Parquet/CSV (`placement`, `traits`, `units`, `items`, `level`) | **Final result only** | Mostly older sets (Set 3 to Set 12+ depending on upload) | `10k to 500k+` matches per dataset, often Diamond+ / Challenger `(published)` | Public download (Kaggle / HF CLI) | `$0` | Check per-dataset licence (often CC0/MIT on Kaggle/HF); good for schema prototyping, **stale for current-set meta** | [kaggle.com/datasets/jpamcb/teamfight-tactics-stats](https://www.kaggle.com/datasets/jpamcb/teamfight-tactics-stats), [huggingface.co/collections/Mr-Bridge/lol-and-tft-ranked-data](https://huggingface.co/collections/Mr-Bridge/lol-and-tft-ranked-data) |
| **Community stats sites (MetaTFT, Tactics.tools)** | Aggregated comp win/top-4 rates, item deltas, augment stats | Aggregate summaries only | Current patch | High-elo & all-rank aggregates | No public bulk API documented | N/A | **Not usable for automated ingest**: site ToS prohibits scraping; Riot also restricts augment/legend win-rate display | [developer.riotgames.com/docs/tft](https://developer.riotgames.com/docs/tft) |
| **Recorded games (Twitch VODs / YouTube / personal OBS)** | Extracted round-by-round board, bench, shop, gold, items, augments, scouted opponents, and player actions | **Round-by-round state + human player decisions** | Current set and patch | `50 to 500+` high-elo matches feasible to extract (`~1,500 to 15,000` planning rounds `(estimate)`) | Local OBS recordings (own games) or VOD archive download (`yt-dlp`) | `$0` (compute + storage) | Own recordings: full eval & training rights. Third-party VODs: personal research/eval only; **do not redistribute raw video or copyrighted broadcasts** | [github.com/yt-dlp/yt-dlp](https://github.com/yt-dlp/yt-dlp) |
| **Offline simulators (`TFT_GOAT`, `tftsimulator`)** | Full internal round state, shop RNG, exact hex grid, combat outcomes | **Exact round-by-round state + counterfactual rollouts** | Set 17 (`TFT_GOAT` data-driven from CDragon) | Unlimited synthetic rollouts | Local open-source Python (`MIT`) | `$0` (CPU compute) | Full eval, training, and redistribution (code/synthetic data); **sim-to-real gap** on complex ability/augment mechanics | [github.com/MielPopsssssss/TFT_GOAT](https://github.com/MielPopsssssss/TFT_GOAT), [github.com/carsonhu/tftsimulator](https://github.com/carsonhu/tftsimulator) |

### 7.2 Training signal, cross-set transfer, and leakage control

- **Training signal for `HOME-2870` and what is missing:**
  - Riot's `tft-match-v1` gives strong labels for **end-state board strength** (`P(top4 | board, traits, items)`) and **combat surrogate calibration**, which is enough to score candidate final boards.
  - Riot's API is **missing mid-game trajectories** (shops, roll/level timing, item slams, and hex positioning). That decision-making signal must come from **extracted recorded games** (imitation / preference pairs from Challenger/GM VODs and own games) combined with **simulator counterfactuals** (`TFT_GOAT` / `tftsimulator`).
- **Cross-set and cross-patch transfer:**
  - Champion names, traits, and set mechanics rotate completely every set (~4 months) and balance numbers shift every 2 weeks.
  - **What transfers:** Structural decision patterns (economy thresholds like 30/50 gold interest, streak preservation, level intervals like 3-2 / 4-2, item-economy principles, and reading a structured state + CommunityDragon mechanics text). Passing current-patch unit/trait descriptions from CommunityDragon inside the prompt lets a System 1 model transfer across patches without retraining on every hotfix.
  - **What does not transfer:** Hardcoded unit-ID embeddings or memorized meta comps from older sets. Never train on old-set unit IDs without mapping them to role/stat descriptors.
- **Mixing sources without evaluation leakage:**
  1. Keep each split key disjoint on its own: group all rows by **`match_id`** first so two players from one match never land on opposite sides of the split, and keep streamers/players and patches disjoint between training and evaluation, recording split keys in `keys.jsonl` as required by `strands-decider` ([data-format.md](https://raw.githubusercontent.com/strands-labs/strands-decider/main/skills/customize-decider/references/data-format.md)).
  2. Use a **temporal holdout**: keep the newest patch (or newest 20% of recorded matches) strictly in `eval/` so no same-game frames, same-streamer sessions, or future-patch leaks enter training.
  3. Keep `Riot tft-match-v1` board-strength rows and simulator rollouts strictly out of the human VOD evaluation split.

**Recommended match-data mix (`HOME-2872`):**
- **Evaluation set:** `100` manually verified single frames + `20` full multi-frame recorded matches with scouting sequences (personal OBS recordings + current-patch high-elo VODs), held out by match ID and patch.
- **Training set (only if baselines fall short):** Current-patch extracted VOD trajectories (disjoint matches/streamers) + Riot `tft-match-v1` Challenger/GM final boards (for board-value scoring) + `TFT_GOAT` / `tftsimulator` synthetic counterfactual pairs.

---

## 8. PoC evaluation plan (`HOME-2866`) and training gate (`HOME-2870`)

### 8.1 Evaluation dataset and labels

1. **Single-screenshot set (`100` frames `(estimate)`):** Stratified across Stages 2 through 6, covering shop roll-downs, augment choices, item slams, full boards, occluded overlays, and two bitrates (`2.5 Mbps` and `6 Mbps`). Labels: ground-truth JSON of every HUD field (`gold`, `level`, `hp`, `stage`, `shop`, `traits`, `items`, `board_units_with_stars_and_hexes`).
2. **Multi-frame scouting sequences (`20` recorded matches, `~400` planning rounds `(estimate)`):** 1 to 2 fps clips containing live scouting switches across opponents, combat transitions, and eliminations. Labels:
   - Ground-truth `opponent_states` timeline and true next-opponent pool $E$ per round.
   - Reference high-elo action choice (buy/hold/roll/level/slam/position) with 3 to 5 plausible candidate actions per decision point, annotated by human/VOD outcome (whether the player won the next combat and final placement delta).

### 8.2 Metrics and baselines

- **State-extraction accuracy:** Exact-match accuracy for scalar HUD fields (`gold`, `level`, `hp`, `stage`), macro-F1 for shop names/traits/items, and hex+unit+star F1 for board detection; plus scouting-state freshness recall across multi-frame sequences.
- **Recommendation quality:** Top-1 agreement with high-elo action choice, Brier score / calibration error on returned action probabilities, and simulator win-rate delta (expected combat win probability gain over the next-opponent distribution $P(o_i)$ vs. baseline heuristic).
- **Baselines (scored on the identical structured-state eval set):**
  1. Simple rule/heuristic baseline (interest + strongest-trait greedy).
  2. Local zero-shot System 1: `pplx-decider-flash-v1.3` (`MACaQ-IQ4_XS` and `Q6_K` on RX 5700 XT Vulkan).
  3. Local zero-shot System 1: `strands-decider-2B-qwen3.5-v1-2610` (CPU / GGUF).
  4. Hosted System 1 ceilings: `typesafe/jev-1.16` (OpenRouter) and `Cloudflare/clef-2` (Workers AI).
  5. Local VLM end-to-end comparison: `Qwen3-VL-4B` (`Q4_K_M` Vulkan) on raw screenshots.
- **Latency & resource metrics:** p50 and p95 time per stage (decode, extraction, decision), peak VRAM (`amdgpu` / Vulkan), and peak cgroup RAM on `storage-1`.

### 8.3 Evaluation gate that justifies post-training (`HOME-2870`)

Do **not** run spot-GPU training until the PoC measures the baselines above. Trigger `HOME-2870` only if:
1. Deterministic state extraction achieves `>= 95%` HUD accuracy and `>= 85%` unit+star F1 (otherwise fix extraction first, because noisy state caps every decision model).
2. Untrained local `pplx-decider-flash-v1.3` / `strands-decider-2B` trails the hosted ceiling (`Jev` / `Clef 2`) or human high-elo agreement by **more than `10` percentage points** (or shows poor probability calibration `Brier > 0.22` `(estimate)` even after temperature recalibration), while the hosted baselines prove the structured-state representation itself is predictive (`>= 70%` top-1 agreement on 4-choice decisions `(estimate)`).
3. At that point, run `strands-decider` `init_from` LoRA fine-tuning on a single rented 24 GB spot GPU (`$1 to $6` per 3-seed run `(estimate)`) on `HOME-2872`'s disjoint training split.
