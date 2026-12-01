These saved RSS fixtures and their provenance come from [PR #7778](https://github.com/jomcgi-org/homelab/pull/7778). The six Scottish channels exercise successful empty observations. The historical South East feed exercises parsing of an item with its original title, description and link.

The Grampian warning and fixture fetch times are synthetic. The RSS channel
credits the Met Office and each warning retains its direct source link.
Reproduce the consumer fixture offline from the Scotland connector directory:

```sh
go run ./cmd/warnings-producer --fixtures internal/warnings/testdata > internal/warnings/testdata/warnings.json
```
