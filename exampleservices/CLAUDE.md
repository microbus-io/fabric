# Examples

Developers and coding agents copy from the examples, so an example shows the recommended way, also where another would work. Keep it
simple: one that covers every edge teaches less.

## An example refuses to start in `LAB` and `PROD`

The examples are open to anyone, so that the tour needs no login. Some of them show the internals of the application, or call an LLM with the
key that the application is configured with. So each returns an error at the top of its `OnStartup` outside `LOCAL` and `TESTING`. The one
exception is `helloworld`, which exposes nothing. `TestExamples_OnlyInDevelopment` checks them all: add a new example to it.

Do not add checks of the deployment to the endpoints of an example, since they never run in another one. The exception is code that a developer
is to copy, such as the `Secure` cookie of `login`, or the pages that hide the details of an error.
