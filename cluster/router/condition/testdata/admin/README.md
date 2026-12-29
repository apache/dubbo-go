# Admin condition-route fixtures

These YAML files are condition rules written by Dubbo Admin. The tests check
that the Go condition router reads them as Admin means them.

- The service and application rules come from Admin's `ConditionRoute` API.
  The service resource name is `BaseServiceReq.ServiceKey()`; the YAML `key`
  holds only the interface name, as Admin's form submits it.
- The instance rules come from `CreateConditionRule` and
  `UpdateInstanceTrafficStatus`. Restoring an instance keeps `=>env=stable`.
- `legacy-enabled-omitted.yaml` is a disabled-service payload from the old
  writer, which omits `enabled`. It checks that an omitted flag does not crash
  the router.

The fixtures were captured from Dubbo Admin `b9ee1b779fd7e87d0097edb5645e9c9176a917a7`
with its writer fix `71c70cf9cff3302e687cf0e482017277e9ff8ed0`. Each file has an Apache license
header added above the captured payload.

## Regenerate

Check out the writer revision in a separate Admin checkout, then run from this
directory:

```sh
./regenerate.sh /path/to/dubbo-admin
```

## Run the tests

The default tests need no external service:

```sh
go test ./cluster/router/condition/...
```

`TestAdminConditionConfigCenterRPC` also writes the rules to a real Nacos and
ZooKeeper and makes real Triple calls. It is skipped unless the addresses are
set. Once an address is set, an unreachable service fails the test:

```sh
docker compose -f compose.yaml up -d --wait
DUBBO_GO_CONDITION_NACOS=127.0.0.1:18848 \
DUBBO_GO_CONDITION_ZK=127.0.0.1:21811 \
go test ./cluster/router/condition -run '^TestAdminConditionConfigCenterRPC$' -v
```

The test starts three Triple providers. A listens on `127.0.0.1` and B on a
local non-loopback IPv4 address; set `DUBBO_GO_CONDITION_PROVIDER_B` to choose
it. A and B need different IPs because Admin disables an IP, not a port. C
carries `env=canary` to check that restoring A keeps the `env=stable`
condition. The fixture IP `127.0.0.2` is replaced with B's IP.

The rules are written where Admin writes them: Nacos data ID = resource name,
group `dubbo`; ZooKeeper `/dubbo/config/dubbo/<resource-name>`, which the Go
ZooKeeper client reads with its default root and namespace. Admin 0.7.0-pre and
earlier wrote `/dubbo/config/<resource-name>`.
