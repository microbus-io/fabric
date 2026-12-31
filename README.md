<a href="https://www.microbus.io"><img src="./microbus-logo.svg" height="100" alt="Microbus.io logo"></a>

[![License Apache 2](https://img.shields.io/badge/License-Apache2-blue.svg)](https://www.apache.org/licenses/LICENSE-2.0)
[![Go](https://img.shields.io/badge/Go-1.27.3+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Reference](https://pkg.go.dev/badge/github.com/microbus-io/fabric)](https://pkg.go.dev/github.com/microbus-io/fabric)
[![Test](https://github.com/microbus-io/fabric/actions/workflows/test.yaml/badge.svg?branch=main&event=push)](https://github.com/microbus-io/fabric/actions/workflows/test.yaml)
[![Discord](https://img.shields.io/badge/Discord-Join-5865F2?logo=discord&logoColor=white)](https://discord.gg/FAJHnGkNqJ)

**Microbus is the only fabric where every agentic workflow runs on a true microservice substrate.** That single design choice gives your workflows security, scale, observability and prompt-driven authoring that bolt-on workflow engines cannot match.

## Documentation

Full documentation lives at **[docs.microbus.io](https://docs.microbus.io)**, including:

- [Get Started](https://docs.microbus.io/get-started/): bootstrap a project, take the agent-guided tour, and build your first workflow or microservice.
- [Agentic Workflows](https://docs.microbus.io/agentic-workflows/): multi-step processes with branching, fan-out, human-in-the-loop interrupts, and durable state.
- [Agentic RAD](https://docs.microbus.io/agentic-rad/): how coding agents drive Microbus development end to end.
- [Microservice Substrate](https://docs.microbus.io/microservice-substrate/): the production-grade fabric that the workflows run on.
- [Security in Depth](https://docs.microbus.io/security-in-depth/): the layered security model.
- [Package Reference](https://docs.microbus.io/package-reference/): the role and exported API of the framework's packages.
- [Release Notes](https://docs.microbus.io/about/release-notes/): per-release changes.

## Quick Start

You'll need a coding agent, such as Claude Code, and [Go](https://go.dev/) 1.27.3+. That is enough to develop on your own machine. When you deploy, you'll also need [NATS](https://nats.io) to connect microservices that run in separate processes, and a SQL database if you use [agentic workflows](https://docs.microbus.io/agentic-workflows/), to hold their state.

Make a directory for your project:

```sh
mkdir -p myproject
cd myproject
```

Ask your coding agent to bootstrap Microbus:

> curl the workflow at microbus.io/bootstrap and follow it

The agent sets up the `.claude/` rules and skills, scaffolds the project, and verifies the build. It then offers you a tour of the examples, after which you can [build your first workflow or microservice](https://docs.microbus.io/get-started/).

## Community

| | |
|---|---|
| Website | [www.microbus.io](https://www.microbus.io) |
| Docs | [docs.microbus.io](https://docs.microbus.io) |
| GitHub | [github.com/microbus-io](https://github.com/microbus-io) |
| Discord | [discord.gg/FAJHnGkNqJ](https://discord.gg/FAJHnGkNqJ) |
| LinkedIn | [linkedin.com/company/microbus-io](https://www.linkedin.com/company/microbus-io) |
| Reddit | [r/microbus](https://reddit.com/r/microbus) |
| YouTube | [@microbus-io](https://www.youtube.com/@microbus-io) |
| Email | info@microbus.io |

## License

Apache 2.0. See the [license](./LICENSE), and the [licenses of the third-party software](./ATTRIBUTION.md) that Microbus uses.
