## Design Rationale

### One store for the connector and the configurator

`ConfigStore` is the one place that loads config files and resolves a property's value for a host. The connector reads
the files of its working directory with it, and the configurator builds the repository it serves and syncs from it. The
two read the same YAML, so they must agree on what it means, down to how a list or mapping value is encoded, whether an
empty value lets a broader domain or the default apply, and how domain keys are normalized. Reading it with one store
makes a file mean the same to both.

A store can be built three ways, for its three callers: `ReadConfigStore` from the files that apply to a directory,
`LoadConfigStore` from the YAML of one file, which the configurator's tests use without writing a file, and
`NewConfigStore` from a map, which the configurator uses to install the values a peer sends it. `Values` returns the map
for the configurator to send its peers and to compare with theirs. The store exposes no other access to its map, and
copies what it is given and what it returns, so that it is not modified once built.

`ReadConfigStore` fails, naming every bad file, when a file cannot be read or does not parse, rather than returning the
values of the others. Starting on part of the files would run a mix of values that nobody chose, and an invalid value
refuses startup anyway, so a bad file is refused the same way. A file that writes one domain two ways, such as
`example.com` and `EXAMPLE.COM`, or one property name two ways within a domain, which differ only in their surrounding
spaces, is bad too: both normalize to one key, and which value wins would depend on the order in which Go iterates a
map, so the same file could resolve differently from one load to the next. A later file overriding an earlier one is
deterministic, since the files load in order.

The reason why a file does not parse can quote the file: the YAML parser's errors include the value, the tag or the
anchor it stumbled on, which can be a password that is not in quotes. The error is logged, so in LAB and PROD the callers
ask `ReadConfigStore` to conceal the reason, and the error names only the file. Do not redact the parser's messages
instead: they are free-form, and some quote the value without quotation marks.

YAML reads an unquoted `!Secr3t` as an empty value with a tag, `!Secr3t rest` as `rest`, and `&Secr3t` as a null with an
anchor, so a password that begins with either would silently be lost. `misreadString` refuses a tag that is not one of
YAML's own, and an anchor on nothing. It cannot catch `&Secr3t rest`, a valid anchor on `rest`, nor `#Secr3t`, a
comment after an empty entry.

`ReadConfigStore` returns nil when no config file applies to the directory, and an empty store when files apply but set
no value. The configurator needs the difference: an emptied file is a newer load that its peers must adopt, while no
file at all is no load. A nil store answers `Value` and `Values` as an empty one, so the connector need not tell them
apart. A config file holds one YAML document; a second one is an error, rather than being ignored, since its values
would otherwise be silently lost, unless it is empty, as in a file that ends in `---`. A null, written as nothing, `~`
or `null`, removes the entry, so that a broader domain or the default applies, while an empty string, written as `""`,
sets the empty value: YAML tells them apart by tag, so a file can both clear an override and set an empty value.
YAML reads a key written `null`, `Null`, `NULL` or `~` as null too, and decoding drops it without an error, so a config
may not have such a name (`NewConfig`) and a microservice may not have the hostname `null` (`httpx.ValidateHostname`).

### One method decides whether a value is valid

`Config.Validate` checks a value against the rule and then the validator, and handles the exceptions: the empty value
of an optional config, a validator that panics, and the error of a secret's validator. The connector calls it wherever
it takes a value, at startup, on a refresh and in `SetConfig`. The package function `Validate` checks a rule alone, for
the default value of a config.

### The `optional` prefix

A rule prefixed with `optional` admits the empty value beside the values the rest of the rule admits, and
`Config.Validate` does not ask the custom validator about it, since a struct or named string config's validator would
reject it.
It is a prefix because a suffix would collide with the regular expression of `str` and the members of `set`, and it
applies to every rule, for one form to remember. The empty value reads as zero through the getter of an `int`, `float`,
`dur` or `bool` config, and as `{}` through that of a struct config, whose `dv8` defaults then apply.
