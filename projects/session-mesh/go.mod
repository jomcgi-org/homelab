module github.com/jomcgi-org/ate-mesh

go 1.27.5

// The homelab integrations import packages of the homelab module.
ignore ./homelab

require (
	github.com/lib/pq v1.12.3
	golang.org/x/sync v0.25.0
	google.golang.org/grpc v1.86.0
	google.golang.org/protobuf v1.36.12
	gopkg.in/yaml.v3 v3.0.1
	nhooyr.io/websocket v1.8.17
)

require (
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261221170044-6871568f69e5 // indirect
)
