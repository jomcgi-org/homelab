# Build from the session-mesh directory, with its own Go module and without Bazel.
FROM golang:1.27-bookworm AS adapters
RUN apt-get update && apt-get install -y --no-install-recommends protobuf-compiler \
    && rm -rf /var/lib/apt/lists/*
RUN go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12 \
    && go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY proto/mesh/v1/*.proto proto/mesh/v1/
RUN protoc -I proto --go_out=paths=source_relative:proto \
        --go-grpc_out=paths=source_relative:proto proto/mesh/v1/*.proto
COPY adapters/substrate/ adapters/substrate/
COPY adapters/kubernetes/ adapters/kubernetes/
COPY adapters/meter/ adapters/meter/
RUN CGO_ENABLED=0 go build -o /bin/substrate-adapter ./adapters/substrate \
    && CGO_ENABLED=0 go build -o /bin/kubernetes-adapter ./adapters/kubernetes \
    && CGO_ENABLED=0 go build -o /bin/meter-adapter ./adapters/meter

FROM scratch AS substrate
COPY --from=adapters /bin/substrate-adapter /
ENTRYPOINT ["/substrate-adapter"]

FROM scratch AS kubernetes
COPY --from=adapters /bin/kubernetes-adapter /
ENTRYPOINT ["/kubernetes-adapter"]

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
COPY examples/local.exs examples/coordination.exs ../examples/
COPY benchmarks/ingress_load_bench.exs ../benchmarks/
CMD ["mix", "run", "--no-start", "--no-halt", "../examples/local.exs"]
