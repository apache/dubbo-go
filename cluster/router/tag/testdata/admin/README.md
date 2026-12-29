# Admin tag-rule fixtures

These YAML files are tag rules written by Dubbo Admin. The tests check that
the Go tag router reads them as Admin means them.

`enabled.yaml`, `updated.yaml`, `force.yaml` and `legacy-disabled-omitted.yaml`
were read back from ZooKeeper after `RuleGovernor.CreateRule` / `UpdateRule` in
Admin `b9ee1b779fd7e87d0097edb5645e9c9176a917a7`. `fixed-disabled.yaml` comes
from the Admin writer fix `71c70cf9cff3302e687cf0e482017277e9ff8ed0`. Each file has an Apache license
header added above the captured payload.

The old writer omits `enabled: false`, so that payload still enables the rule:
an omitted `enabled` defaults to true. The fixed writer writes `false`. The
tests check both.

## Regenerate

From a checkout of the Admin revision, with a disposable ZooKeeper:

```sh
go run /path/to/dubbo-go/cluster/router/tag/testdata/admin/generate.go \
  -zookeeper zookeeper://127.0.0.1:2181 -out /tmp/tag-fixtures
```

The generator writes `/dubbo/config/tag-compat-provider.tag-router`, captures
four payloads and deletes the node. Its `disabled.yaml` is the legacy or the
fixed disabled fixture, depending on the Admin revision.

## Run the tests

The default tests need no config center:

```sh
go test ./cluster/router/tag
```

`TestAdminTagConfigCenterRPC` starts two real Triple providers, loads and
watches their application's rule from a real config center, and checks the
providers each call reaches through updates, disabling, fallback, force and
deletion. Each backend is skipped unless its address is set:

```sh
DUBBO_TAG_NACOS=127.0.0.1:8848 \
DUBBO_TAG_ZOOKEEPER=127.0.0.1:2181 \
go test ./cluster/router/tag -run TestAdminTagConfigCenterRPC -v
```

Use disposable services; the Nacos endpoint must accept unauthenticated
configuration requests. Each run uses its own application key and removes it.

The rules are written where Admin writes them: Nacos group `dubbo`, data ID
`<provider-app>.tag-router` (so the consumer must set
`config-center.group=dubbo`); ZooKeeper
`/dubbo/config/dubbo/<provider-app>.tag-router`, the Go default root and
namespace. `TestAdminTagZooKeeperDefaultRPC` checks that path on its own.
