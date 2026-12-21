# login.example

## Agent Instructions

This microservice uses authentication APIs. See `.claude/rules/auth.txt` for the conventions.

## Redirecting after login

`Login` and `Logout` redirect with a `303`, on which the browser makes a `GET`. Do not use a `307`: the browser would
repeat the `POST` of the login form, password included, to the next page, and a page that takes only a `GET`, such as
`ManagerOnly`, would not be found.

`Login` redirects to `src` only when it is a local path, else to `Welcome`. The ingress's error-page redirect fills
`src` with the denied page's path, but anyone can send a link with their own `src`, so an unchecked one is an open
redirect. Excluding `://` is not enough: a browser reads `//host` as protocol-relative, reads a backslash as a slash,
and drops tabs and newlines, so `/\host` and `/<tab>/host` are `//host` too. `isLocalPath` rejects those characters
outright rather than normalizing them and checking the result, because `http.Redirect` cleans the path before writing
`Location`, and `path.Clean` does not treat a backslash as a separator: `/./\host` normalizes to `/.//host`, which
passes, but is written as `/\host`.
