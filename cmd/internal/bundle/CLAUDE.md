# cmd/internal/bundle

Reads an application from the `main.go` that `--bundle` names, and returns its microservices with what each of them does on
the bus: the requests it makes, the events it hooks, and its own subscriptions. `cmd/gencreds` turns that into NATS
permissions, and `cmd/gentopology` into the edges of its diagram.

The rule it must keep: a call is granted to the microservice that makes it, or it gives a warning. A grant that is missing
shows only in production, as a `404` `undelivered`.

Read the common forms of a call, and for any other give a warning that says how to write the call in one of them. Do not
extend the analysis to follow a rare form exactly: each one has more behind it, and a wrong guess grants a call to the
wrong microservice. A form so rare that it needs no warning, such as a microservice given to a dependency as the key of
a map, or a method that only an instance of a generic type gives to an interface, is left out.

## How the application is read

`go list -export -deps` lists every package that is built into the application, with its compiled form, for the system and
the build tags of the environment. An application thus has only its own code: a claims transformer of the application that
has the token services is not counted in the one that has the foreman.

The packages that can make calls, those that use Microbus directly or through another, and those of the main module, are
checked with `go/types` from their code. The packages that they import come from their compiled form, so the
dependencies are not checked again. A package of the project that does not import Microbus can still make a call,
through an interface of its own with the `GET` of the connector, which a microservice satisfies. A dependency outside
the main module can too, and is not read: a microservice that the code gives to a function of such a package, or stores
in a variable of the package or a field of its types, as an interface or a type parameter that can make requests, gets a
warning (`unread`, `storeUnread`), also in a list, a map or a channel, or as the result of a function (`heldTypes`).
Those that the `application` and `connector` packages are built of are the framework's, and are not read: their requests
are covered by the rules that every microservice has, or are made on behalf of the code that calls them, such as those
of a distributed cache. On the framework's own application, the reading and the checking take about 0.5s with a warm
build cache, on an Apple M1 Pro.

The code must compile. A file that the build leaves out and that imports the framework, an `*api` package or the main
module gets a warning, since its calls are not seen, and so does one with a call that has the form of a request, such as
`svc.GET(ctx, url)`, which needs no import; one with the build constraint `ignore` is a program of its own.

A package and its compiled form are two views of it, whose objects differ: `*orders.Service` from one is not identical to the
same type from the other. So a function is identified by its full name (`funcKey`), a microservice's type by the path of its
package and its name, and a method that can be called through an interface is found by the names of the interface's methods
rather than with `types.Implements`.

**Its microservices** are those whose `NewService` the code that it can run uses, in any way, so it does not matter how a
microservice gets to `app.Add`, and a factory that nothing calls adds none (`discover`). What can run depends on the
microservices, whose code runs, so the two are found together until no more are found. Its hostname is the one of its
`definition.go`. Two packages with the same hostname, such as a microservice and a stand-in for it, share the credentials
of that hostname, which grant what each of them calls.

## Which microservice makes a call

A call is made with something: the argument of `xapi.NewClient(svc)`, `NewMulticastClient`, `NewMulticastTrigger` and
`NewHook`, or `svc` in `svc.Request`, `svc.Publish`, `svc.GET`, `svc.POST` and `svc.Subscribe` (`srcOf`).

1. **Its type** names the microservice if it is the `Service` or the `Intermediate` of a microservice's package.
2. **A parameter** of the function, which the function does not set, makes the call one of the function's callers. Each call
   of the function makes it with what it gives the function there, by the same rules, so a parameter passed on to another
   function is followed too (`summaries`, `sites`, `resolve`). A method expression, `(*T).M(x, args...)`, is a call of `M`.
3. **The microservice of a client**, in a method of the client that is written by hand, such as `RunAndParse` in
   `foremanapi/clientext.go`: its calls of `_c.Run(...)`, also through `_c.ForHost(h)` and `_c.WithOptions(...)`, and its
   uses of `_c.svc` are made by whoever calls the client, with the client's `ForHost` unless it sets its own. A receiver
   used in any other way, such as given to a function or taken as a method value, and a client that the method keeps in a
   variable, are not followed, and get a warning where the method is called. A method written by hand that returns a client
   is granted as a client that is kept.
4. **Anything else is unknown**, and the call gets a warning, never a grant.

The code of a microservice, its package and the packages in its directory, is no exception. Do not take a call there for one
of that microservice because its code makes it: another microservice can reach that code, in a field of an argument, a
package variable, or a call of a function literal, and its calls, `:666` included, would be granted to the owner of the code
without a warning. A microservice that keeps itself, such as in a field of a helper, does so by its own type.

Do not follow a microservice through variables, fields, maps or interfaces, nor take it from the code around the call. Following
names through the syntax grants calls to the wrong microservice, `:666` included, or to none without a warning: a value taken
from a sibling argument, a variable set in another file, a function whose known caller hides an unknown one. A guess fails in the worst direction, since a wrong caller takes the warning away.
Following only parameters, by their position, needs no guess: each call site gives the argument.

A function whose calls are made by its callers must have callers that the code shows. One that is used as a value, or a
method that can be called through an interface, gets a warning, since its callers cannot be found. That includes an
interface that only a type that embeds the type of the method implements (`embedding`). The interfaces are those that
the packages of the application declare, those that the code writes out, such as a parameter of type `interface{ Run()
}`, and the instances of generic ones, whose methods with a type parameter match a method of that name.

**Code that the application does not run gives neither a grant nor a warning** (`reachability`), so a shared function
that only another application of the project uses is not counted there, `:666` included, nor is a function in the
directory of a microservice that nothing calls. The `NewService` of the application's microservices, its `main` and
`init` functions, and every method, since an interface can call it, can run, and so can whatever they call or use as a
value.

**A call on `:666` through a parameter is not granted**, and gets a warning. It is the right to mint tokens with any claims, and a
new caller of a shared function would gain it without a call to the trust root in its own code. It is granted only where the
type of the microservice names it. A method of a client written by hand passes it on only for an endpoint of
the client's own microservice, which its caller names as plainly as by calling the endpoint: `_c.Mint` in `accesstokenapi`.
A request that it makes with `_c.svc`, or a client of another microservice, is made through it as through a parameter. A
call on `:666` with a `ForHost` that is not a literal is not granted either, and gets a warning, since it would be granted
the trust root port of any host.

## What a call is granted

- **A client called in the expression that creates it** is granted the endpoint that it calls, with its `ForHost`: the literal,
  or `*` for anything else. A method of the client that is not an endpoint is one written by hand, which is read as above.
- **A client that is not called there**, such as one kept in a variable, is granted every endpoint of its microservice,
  or every event for a hook, other than those on `:666`, with a warning. It is granted on the host that it is created
  with, or on any host if that is not a literal, or if a method written by hand returned the client, since the method
  can have set another. If the code sets the host of a client that it does not create in the same expression, it is
  granted on any host.
- **A request** is made with `Request`, `Publish`, `GET` or `POST` of a microservice, also through an interface or a type
  parameter with the method of the connector. It is granted its literal URLs, each with each literal method, `POST` if none.
  Its options are read in the function that makes it, through the variables and the `append` calls that build them
  (`optionVars`). A URL or options that are not in sight are granted any URL other than on `:666`, with the method if it is
  a literal, and a warning.
- **A variable of options** is read only in a few forms that no other code can change (`optionVars`): declared with a
  literal of options, or with none, added to by an append that is assigned back to it, and spread into a request or into
  `pub.Options`, directly or through `append`. A receiver, a parameter, and the variable of a type switch hold options
  that the function does not show. Any other use, a read of an element or of its length included, puts its options out
  of sight. A list of what is safe is short, and the analysis needs no case for each kind of change, such as a `copy`
  into the slice, a view of it that another variable holds, or a function that it is given to.
- **`pub.Grant` and `pub.GrantURL`** in the options of a request take the place of that broad grant, and end its warning. The
  request is refused at run time unless it matches them, so granting them is what the request can do. That holds only for a
  grant that every such request has: one in the arguments of the request, or in the literal that declares the variable of
  its options. A grant that an append adds, such as in a branch, may be missing from a request, which then goes anywhere,
  so it gets the broad grant and the warning, as does one that is not a literal. A grant is parsed as the run time parses it (`internal/grant`), so one that the run time refuses gets a warning.
- **A subscription** on the microservice's own hostname is covered by the rules that every microservice has. One on another
  hostname, such as `//root`, is granted from its literal route. One whose route is not a literal gets a warning and no grant,
  since a subscription on any hostname would receive the requests of every other microservice.
- **A subgraph** grants nothing, since the foreman calls it, and is counted only for the diagram.
- **An executor** grants nothing and gets a warning, since the `Executor` is for tests.
- **`SetHostname`** on a microservice gets a warning, since its credentials are signed for the hostname of its
  `definition.go`.

A warning about a call is given only when it is granted to a microservice of the application, or when its microservice is
unknown, or is one that the application does not have. The code of a microservice that the application does not create runs
only where other code calls it, so a microservice whose package is built in for its types gives none.
