# KanCode

A lightweight native code editor built with Go and [MyGo](https://github.com/egoist/mygo).

## Development

Building and testing require Go 1.27+ and Git 2.36+. KanCode runs on macOS 26+, Windows, and Linux (GTK 4.14+ and WebKitGTK 6.0).

```sh
go tool mygo dev            # run with live reload
go tool mygo build          # build app bundle or executable
CGO_ENABLED=0 go test ./... # run tests
```

## License

MIT. See [LICENSE](LICENSE).