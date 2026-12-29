# eventsink.example

## Design Rationale

This microservice demonstrates the receiving side of events. It reacts to those of `eventsource.example`, which does not know about it: any number of sinks can be added without a change to the source.

The registrations are kept in a package-level map, which stands in for a database that the replicas of a microservice would share. It is keyed by plane, so that tests that run in parallel in one process do not see each other's registrations. Do not copy it into a real microservice: it is lost when the process stops, and replicas in other processes do not see it.

Blocking an email that is already registered is a courtesy to the user, not a guarantee. `OnRegistered` can arrive after `Register` returned, so two registrations of one email in quick succession can both be allowed. A real application would have the owner of the data enforce it, such as with a unique index.
