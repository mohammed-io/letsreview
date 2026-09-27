# Stream pipeline stdout live + graceful stop

## Context

The pipeline page (`#/project/<id>/pipeline/describe`) shows a pass's agent
stdout only after the harness exits: `loggedRunner.Run` fires `OnPassLog`
once per invocation (post-exit), and `execBounded` buffers stdout in a
`limitedBuffer`. The SSE `log` transport (QALAMIO-57) and the web cache
wiring already exist — only the producer side is batch-at-end.

The user also wants a Stop button above the output box that gracefully
kills the running harness. The server already tracks per-project cancel
entries (`pipelineCancels`, used by shutdown `cancelPipelines`), and
`execBounded` kills the process group on ctx cancel — but with SIGKILL and
no user-facing endpoint.

## Value

Reviewer sees harness progress live (CI-style), can tell a hung quota loop
from progress, and can stop a bad run without killing the server.

## Alternatives considered

- Poll the log endpoint every 500ms: works without layergen changes but
  re-downloads the full log per tick and still needs the stop endpoint.
- Push raw JSONL unwrap for opencode: skipped — live log shows raw
  harness stdout (honest, matches CI logs); the pass still consumes the
  unwrapped text.

## Todos

- [ ] layergen: `execBounded` streams stdout via an extra io.Writer;
      graceful cancel (SIGTERM group → 3s WaitDelay → SIGKILL) via
      cmd.Cancel/WaitDelay; `terminateProcessGroup` on unix/windows
- [ ] layergen: `StreamedRunner` (SetOutputSink); `RunnerConfig` impl;
      `passLogStreamer` coalescing writer (≤1 flush/200ms); loggedRunner
      emits header chunk, streams body chunks, appends error chunk
- [ ] server: POST .../pipeline/stop cancels the project's live run/retry
      contexts (409 when idle)
- [ ] web: stopPipeline() + Stop button in PassLogPane header
- [ ] tests: streamer coalescing, loggedRunner streamed flow, execBounded
      graceful TERM, server stop endpoint
- [ ] HANDBOOK/README doc sync

## Acceptance

- Browser on the describe page shows output growing while a slow harness
  runs (chrome-devtools verified against a live run)
- Stop button terminates the harness process (SIGTERM first), pass flips
  failed with a canceled message, retry still works
- Full go test/vet/build green

## Notes

- Keep full-frame SSE semantics (each flush republishes the whole pass
  log); coalescing bounds frame rate.
- Shutdown cancelPipelines inherits the graceful TERM path.
