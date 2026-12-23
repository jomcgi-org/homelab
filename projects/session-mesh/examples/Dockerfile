# Build from the session-mesh directory, without a parent Go module or Bazel.
FROM golang:1.27-bookworm AS adapters
RUN apt-get update && apt-get install -y --no-install-recommends protobuf-compiler \
    && rm -rf /var/lib/apt/lists/*
RUN go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12 \
    && go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
WORKDIR /src
COPY proto/mesh/v1/*.proto proto/mesh/v1/
RUN go mod init "$(sed -n 's/^option go_package = "\(.*\)\/proto\/mesh\/v1;.*/\1/p' proto/mesh/v1/common.proto)" \
    && go get google.golang.org/grpc@v1.86.0 google.golang.org/protobuf@v1.36.12 \
        github.com/lib/pq@v1.12.3 golang.org/x/sync@v0.25.0 \
    && protoc -I proto --go_out=paths=source_relative:proto \
        --go-grpc_out=paths=source_relative:proto proto/mesh/v1/*.proto
COPY adapters/substrate/ adapters/substrate/
COPY adapters/meter/ adapters/meter/
RUN CGO_ENABLED=0 go build -o /bin/substrate-adapter ./adapters/substrate \
    && CGO_ENABLED=0 go build -o /bin/meter-adapter ./adapters/meter

FROM scratch AS substrate
COPY --from=adapters /bin/substrate-adapter /
ENTRYPOINT ["/substrate-adapter"]

FROM scratch AS meter
COPY --from=adapters /bin/meter-adapter /
ENTRYPOINT ["/meter-adapter"]

FROM elixir:1.18.4-otp-27 AS control
RUN apt-get update && apt-get install -y --no-install-recommends protobuf-compiler curl \
    && rm -rf /var/lib/apt/lists/* \
    && mix local.hex --force && mix local.rebar --force
WORKDIR /src/control
COPY control/mix.exs ./
RUN mix deps.get && mix deps.compile
COPY proto/mesh/v1/*.proto ../proto/mesh/v1/
COPY control/config/ config/
COPY control/lib/ lib/
RUN mix escript.build
COPY examples/local.exs ../examples/
COPY benchmarks/ingress_load_bench.exs ../benchmarks/
CMD ["mix", "run", "--no-start", "--no-halt", "../examples/local.exs"]
