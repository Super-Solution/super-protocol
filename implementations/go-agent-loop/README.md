# go-agent-loop

The agent loop of the Super libs in Go: a **state machine with no I/O**, the tool-argument repair that runs before
it, a driver, one provider (OpenAI Chat Completions) and an HTTP transport. Standard library only. Draft: the
shapes follow [`docs/AGENT-LOOP.md`](../../docs/AGENT-LOOP.md) and may change with it.

```go
model := &agentloop.OpenAIChat{Transport: &agentloop.HTTPTransport{BaseURL: "https://router.example/v1", APIKey: key}, Model: "model-id"}
driver := agentloop.Driver{Model: model, Tools: myTools, Person: me, Spec: agentloop.RunSpec{RunID: "run_1", Tools: defs}}
out, err := driver.Run(ctx, history) // out.Events: run events; out.History: what the model saw
```

Values crossing the boundary are JSON (`*Object`, `[]any`, strings, numbers). `*Object` keeps key order, because a
request body is `JSON.stringify`'s bytes. A host that must survive a restart drives `LoopMachine` itself: `snapshot`
after each input, `resume` on a new machine.

```sh
go test -race ./...   # the loop cases, the repair cases and the shadow replay, read from ../../conformance
```

Not here: retries, Anthropic and the Responses dialect, images and files, context building, a tool registry with
argument validation, an MCP client, persistence.
