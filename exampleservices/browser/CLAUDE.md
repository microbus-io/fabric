# browser.example

## Fetching a URL that a user chose

The user names the destination, so nothing about it is trusted:

- The request goes through the HTTP egress, which refuses destinations that are not public, other than in `LOCAL` and
  `TESTING`. Do not check the URL here instead: a hostname can resolve to a private address, and a site can redirect to one.
- `Max-Response-Size` keeps a site from sending more than the page is meant to show. A larger page is a `502`.
- The request is a new one. Do not copy the headers of the user's own request to it, whose cookies are not the site's.
- Both the URL and the content are escaped on the page.

There is no login, so that the tour can start with the page. An application sets `requiredClaims` to say who may have it
fetch URLs.
