## Configurator Core Service

Create a core microservice at hostname `configurator.core` that centralizes configuration value distribution to all microservices in the application.

The microservice maintains an in-memory repository, a `cfg.ConfigStore` that is replaced whole whenever its values change, protected by a `sync.RWMutex`.

On startup, read the config files with `cfg.ReadConfigStore` on the current working directory, concealing the reason why a file does not parse in LAB and PROD: `config.yaml` and then `config.local.yaml`, in each directory from the filesystem root down to the working directory, a later file overriding the values of an earlier one, so a file closer to the working directory wins. After loading, go live with `svc.ActivateAutomaticSubscriptions()` so that `Values` and `SyncRepo` can answer, since the microservices fetch from `Values` as soon as they are asked to refresh. Then broadcast the repository to replica peers via `SyncRepo`, waiting 5 seconds at most and logging the peers that fail to answer, and launch `Refresh` with `svc.Go`, logging its error, so that the startup neither fails on a microservice's error nor waits for the microservices' answers.

The repository YAML format is:

```yaml
hello.example:
  Greeting: Ciao
all:
  SharedProp: value
```

The `all` key is a wildcard that applies to every hostname. Value lookup is specificity-ordered: an exact hostname match beats a suffix match (`example` matches `hello.example`), which beats `all`. Segments are resolved right-to-left - `core` is less specific than `ingress.core` which is less specific than `http.ingress.core`.

Expose these endpoints:

- `Values` on `:888/values` - takes `names []string`, reads `frame.Of(ctx).FromHost()` to identify the caller, and returns the map of matching values from the repository. Read-locked.
- `Refresh` on `:444/refresh` - syncs the repository with the replica peers, then refreshes every microservice on the caller's context, without coalescing concurrent callers. Multicasts `ConfigRefresh` to all microservices via `controlapi.NewMulticastClient(svc).ForHost("all").ConfigRefresh(ctx)`. Logs every error a microservice returns, `404` included, and returns them all, joined.
- `SyncRepo` on `:127/sync-repo` (multicast, no queue) - accepts a `timestamp time.Time` and `values map[string]map[string]string` from a peer. The port is private to the replicas. Ignores requests from self (same `FromID()`). Compare and install under one write lock. If repos are equal, keep the later of the two timestamps. If they differ, the newer timestamp wins, and on equal timestamps the higher JSON text of the values wins: if incoming wins, replace the local repo; otherwise re-broadcast the local repo to peers.
- `PeriodicRefresh` ticker at 5-minute intervals - does what `Refresh` does, for the microservices that missed a refresh or failed one. Waits at most a minute for their answers.

The `repoTimestamp` is the time at which the winning replica loaded its config files, zero if there were none, and is used to resolve conflicts during peer sync.
