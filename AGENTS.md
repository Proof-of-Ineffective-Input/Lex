# AGENTS.md

This file provides guidance to agents when working with code in this repository.

## Lex

A Go MCP server: a local-first Exa-like web search + fetch, with Exa as the primary remote engine and DDG as fallback.

Core idea: search results embed full-page content via BM25 sentence re-ranking, so a separate fetch is usually unnecessary.

## Build

```powershell
go build -ldflags="-s -w" -o lex.exe .
```

## Non-obvious facts

- Module name `lex`; Go `1.25.5`.
- No linter config. Tests exist only in `pkg/hook` (4 files) and `pkg/rerank` (1). **`pkg/search` has no tests**, and CI runs no tests.
- MCP tools: `web_search_exa` / `web_fetch_exa` (`main.go:38,45`). Registry is the `tools []toolSpec` slice (`main.go:36`); schemas inferred from jsonschema tags.
- `FetchArgs` (`main.go:24`) takes a **single `url`**, not an array — arrays break Gemini's `function_declarations` validation. Multi-URL is expected to come from the model issuing parallel tool calls.
  - `char` is a **per-window** size (`main.go:26`), clamped `[2000, 100000]` by `pkg.NormalizeLimit` (`pkg/clawer.go:113`), rounded to nearest 1000. It bounds one response only.
  - Long pages paginate via `start_index` + `pageWindow` (`main.go:111`); the response carries `next_start_index` (0 = done). There is **no** `query` rerank and **no** `"full"` sentinel anymore.
- `SearchArgs` (`main.go:17`): `query` + `max_results` clamped `[5, 50]` (default 10).
- Hook system (`pkg/hook/registry.go`): `Match`/`Fetch`/`PreferRemote`; `Match()` returns first registered hit else `HTMLHook{}` fallback (not registered). `ExaFetcher` var is injected by `search.init` (`pkg/search/exa.go:253`); nil disables the remote leg.
  - Registered hooks: `YTHook` (`ytb.go`), `XHook` (`x.go`, FxTwitter API), `OfficeHook` (`office.go`), `HNHook` (`hn.go`, Hacker News comment tree).
  - `PreferRemote` gates the Exa-first chain (`pkg/clawer.go:192`): only HTML + PDF prefer remote (12s budget, fall back local); YT/X/non-PDF Office stay local-first.
- `YTHook` (`pkg/hook/ytb.go`): transcripts come **entirely from Exa** (yt-dlp caption paths were dropped due to PO-token gating); yt-dlp fetches **comments only** (100 cap, 60s budget, batched browser-cookie race). Worst-case yt-dlp timeout does not block the transcript.
- `pkg/httpapi` (`server.go`): optional Exa-compatible HTTP `/search` endpoint behind `--exa-api` (`main.go:54`) for Kelivo. Ports probe from `8931`; writes `lex-http-port` under `os.UserCacheDir()`. Shares the 30-min search cache with the MCP path.
- Search engine chain: `Searcher` interface (`pkg/search/search.go:20`), `Execute` tries in order (first non-empty wins). `init` in `pkg/search/exa.go` registers `ExaSearcher` then `DDGSearcher`.
- Concurrency: `sem(8)` in `FetchAll` (`pkg/clawer.go:142`) + per-host limiter (2). Fetch cache is URL-keyed, 5-min TTL, limit-agnostic (truncated on read).
- Search tiering: BM25 page-score sort → top half gets full 3000-token budget, bottom half 1500.
- CI cross-compiles Windows/Linux/macOS (amd64+arm64) with `-ldflags="-s -w"`.
