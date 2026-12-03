# Contributing to SocioTerm

Thanks for your interest! Issues and pull requests are welcome.

## Workflow

1. Fork the repository and create a branch from `main`.
2. Make your change, with tests where it makes sense.
3. Check it locally:

   ```sh
   gofmt -l .        # should print nothing
   go vet ./...
   go test ./...
   ```

4. Open a pull request describing what changed and why. CI runs the same checks
   on Linux, Windows and macOS.

Only the maintainer merges pull requests.

## Adding a platform

Each messaging service is an adapter in `internal/adapters/<name>` that implements
`core.Adapter`:

```go
Start(ctx, emit)            // connect; push new messages with emit(core.MessageEvent{...})
Chats(ctx, limit)           // recent chats, newest first
History(ctx, chatID, limit) // messages of one chat, oldest first
Send(ctx, chatID, text)     // send a text message
```

Add a `login`/`logout` command for it in `cmd/socioterm/main.go` and register the
adapter in `runUI`. The `mock` adapter is the smallest working example.

## Ground rules

- **Never commit secrets**: session files, `config.json`, API keys, cookies or
  message databases. They are git-ignored; keep it that way.
- Don't add features meant for spam, scraping other people's data, or automated
  mass messaging. SocioTerm is a client for a person's own accounts.
- Keep tests free of real accounts and network access.
