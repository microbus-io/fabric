## Login Microservice

Create an example microservice at hostname `login.example` that demonstrates JWT-based authentication and role-based authorization using Microbus's bearer token core service.

## Actor Type

Define an `Actor` struct in `actor.go` (not `service.go`) with fields `Subject string` (JSON tag `sub`) and `Roles []string` (JSON tag `roles`). Add convenience methods: `IsAdmin() bool`, `IsManager() bool`, `IsUser() bool` (each calling `HasRole`), `HasRole(role string) bool` (using `slices.Contains`), and `String() string` (encodes it as JSON).

Role letters: `"a"` = admin, `"m"` = manager, `"u"` = standard user.

## Hardcoded Users

Three hardcoded users, all with password `"password"`:
- `admin@example.com` - roles `["a"]` (admin only, not a standard user)
- `manager@example.com` - roles `["m", "u"]` (manager is also a standard user)
- `user@example.com` - roles `["u"]`

## Endpoints

Five web handler endpoints:

- `Login` on `ANY /login` - renders `resources/login.html` (template with fields `U`, `Src`, `Denied`). It takes the credentials from the body of a `POST` only. If they are valid, calls `bearertokenapi.NewClient(svc).Mint(ctx, claims)` with `sub` and `roles` claims, sets the JWT as an `HttpOnly` cookie named `"Authorization"` (expiry derived from the JWT's `exp` claim), then redirects with a `303`, so that the browser does not send the form to the next page. If a `?src=` param was provided and is a local path (`isLocalPath`: starts with a single `/`, not `//`, and contains no backslash, tab, newline or carriage return), redirects to `src`; otherwise redirects to the externalized `Welcome` URL via `svc.ExternalizeURL(ctx, loginapi.Welcome.URL())`. On failed login, re-renders the form with `Denied: true` and without the password.

- `Logout` on `ANY /logout` - clears the `Authorization` cookie by setting `MaxAge: -1`, then redirects with a `303` to the externalized `Login` URL.

- `Welcome` on `ANY /welcome`, `requiredClaims: roles->'a' || roles->'m' || roles->'u'` - parses the actor from the request frame using `frame.Of(r).ParseActor(&actor)`, then renders `resources/welcome.html` with the `Actor` struct and all the claims as indented JSON, parsed into a `map[string]any`. Do not show the access token itself, which is internal. Accessible to any authenticated user.

- `AdminOnly` on `GET /admin-only`, `requiredClaims: roles->'a'` - renders `resources/admin-only.html`. Accessible only to admins.

- `ManagerOnly` on `GET /manager-only`, `requiredClaims: roles->'m'` - renders `resources/manager-only.html`. Accessible only to managers.

## Downstream Dependency

Imports `bearertokenapi` for `Mint`. The `bearer.token.core` service must be present in the app.

## Resources

HTML templates in `resources/`: `login.html`, `welcome.html`, `admin-only.html`, `manager-only.html`.

## Non-obvious Details

- Import `github.com/golang-jwt/jwt/v5` to read the `exp` claim of the minted JWT with `ParseUnverified`, for computing the cookie's `MaxAge`.
- The cookie `Secure` flag is set in the `LAB` and `PROD` deployments, which are expected to be served over HTTPS. Do not set it by `r.TLS`, which is always nil in a request that arrives over the bus.
- The cookie `Path` is always `"/"` so it applies to the entire site.
- The cookie is `SameSite=Lax`, so that the browser does not send it with a form that another site posts.
