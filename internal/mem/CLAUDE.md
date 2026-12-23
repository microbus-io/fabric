# internal/mem

## Design Rationale

### The memory of the process is read in the order of who decided it

- **`GOMEMLIMIT` first.** It is the operator's own statement of the budget, works the same in and out of containers, and
  the Go runtime enforces it. `debug.SetMemoryLimit(-1)` reads it, and `math.MaxInt64` means that it is not set.
- **Then, on Linux, the tightest limit on the process's cgroup and every ancestor.** Do not read only
  `/sys/fs/cgroup/memory.max`, which is the limit only when the process's cgroup is the root of its namespace. The
  `MemoryMax=` of a systemd service, the limit of a pod on a parent of its container, and a container that shares the
  host's cgroup namespace all put the limit elsewhere. The path comes from `/proc/self/cgroup`, and one that does not
  exist under the mount is walked up until it does.
- **The cgroup filesystem is assumed at `/sys/fs/cgroup`,** mounted from the root of the hierarchy, of the process's
  cgroup namespace or of its own cgroup, as container runtimes do. `/proc/self/mountinfo` is not parsed for another
  layout, where `GOMEMLIMIT` tells the limit.
- **Values of 2^62 and up are no limit.** cgroup v1 reports none as a number just under 2^63, and v2 writes `max`.
- **Physical memory caps the answer of the cgroup,** so one that is absent or cannot be read still yields a number.
- **Nothing outside Linux,** since there is no portable way to read the physical memory without a dependency.

The code is a copy of the `internal/memlimit` package of Dwarf, which cannot be imported. Fix a bug in both.

`limit_linux_test.go` runs on Linux only. On macOS, compile it with `GOOS=linux go test -c` and run it in a container.

### The bodies that a proxy relays may take a quarter of its capacity

A body is held more than once while it is relayed: in the buffer it is read into, which grows by doubling, in the
fragments that are published, and in those that are reassembled when the receiver is in the same process. Measured with
one body of 200MB, sender and receiver in one process, the heap in use, garbage included, peaked at 2.2 times the size of
the body for the HTTP ingress and at 3.1 to 3.5 times for the HTTP egress in-process, and at 3.0 to 3.2 and 4.2 times
over NATS. `BodiesLimit` therefore takes a body to need four times its size.

The capacity defaults to a quarter of the process's memory, which is read once, because `systemLimit` reads files and the
limit is needed for each request. Each microservice counts what it holds itself, against its own capacity. Do not tune the
quarter for a certain set of proxies, since an application can have any number of them.

It is an estimate, and not a guarantee. Do not refine it by counting each buffer: every copy and every change of owner
would have to be counted right, and a mistake shows only as a limit that is too high or too low.
