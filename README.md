readeef
=======

readeef is a self-hosted feed aggregator. Similar to Google Reader, but on your own server.

For a more detailed description, [click here](https://www.sugr.org:32443/en/products/readeef).
Some screenshots may also be had [on this page](https://www.sugr.org:32443/en/products/readeef#gallery)

Quick start
===========

readeef is written in Go, and as of October 2017, requires at least version 1.8 of the language. The currently supported databases are PostgreSQL, and SQLite. SQLite support is only built if CGO is enabled. The later is not recommended, as locking problems will occur.

A single binary may be built from the sources. It current contains three subcommands, one for starting the server, one for rebuinding the search index (while the server is stopped), and an administrative command, for manipulating users. Since readeef can use bleve for FTS capabilities, bleve-specific tags (e.g.: libstemmer, cld2, etc) should be passed here.

> go build github.com/urandom/readeef/cmd/readeef

The optional desktop client builds with `go build ./cmd/readeef-client`.
On Linux, install the GTK 3 and WebKitGTK 4.1 development packages with
`pkg-config` before building the client or running `go test ./...`.

Unless you are using SQLite, readeef will need to be configured as well. readeef uses TOML for configuration. A minimal configuration file might be something like this:

```
[db]
    driver = "postgres"
    connect = "host=/var/run/postgresql user=postgresuser dbname=readeefdbname"
```

You may provide the standalone server with a config files. The default server configuration is documented in godoc.org under the variable: [DefaultCfg](http://godoc.org/github.com/urandom/readeef/config#pkg-variables).

> ./readeef -config $CONFIG_FILE server

The source comes with an embedded UI using angular 4. A different UI may be provided by providing a path to it via the following configuration directive:

> [ui]
>      path = "/path/to/a/different/ui"

All three subcommands come with a comprehensive usage text:

> readeef search-index --help

### Adding a user

As a first step, you might want to add a new user to the system, using the 'user-admin' subcommand:

> readeef -config $CONFIG_PATH user-admin add $USER_LOGIN $USER_PASS

### Turning a user into an admin

You might then want to turn that user into an administrator:

> ./readeef -config $CONFIG_FILE user-admin set $USER_LOGIN admin true

### Connecting a FreshRSS client

Add `"freshrss"` to the emulator list in your TOML configuration and restart readeef.

```toml
[api]
    emulators = ["freshrss"]
```

Select FreshRSS or Google Reader in your client and sign in with your readeef
login and password. Use `https://your-server/api/v2/freshrss/api/greader.php`
as the API URL. If the client adds `/api/greader.php` automatically, enter
`https://your-server/api/v2/freshrss` instead.

The emulator supports subscription and folder management, unread counts,
article sync, and read and starred states. Folders correspond to readeef
feed tags. Per-article labels and custom feed titles are unsupported.

FreshRSS sync uses the time each article first reached readeef. Upgrading to
database schema version 5 assigns existing articles the upgrade time, so the
first sync may return older articles again. Explicit item requests accept up
to the configured article limit or 500 IDs, whichever is lower.

### Connecting a Miniflux client

Add `"miniflux"` to the existing emulator list and restart readeef.

```toml
[api]
    emulators = ["miniflux"]
```

Enter `https://your-server/api/v2/miniflux` as the server URL. Clients append
`/v1` to this address. Use your readeef login and password for HTTP Basic
authentication, or create an API key for each client.

```sh
curl -u "$USER_LOGIN" -H 'Content-Type: application/json' \
    -d '{"description":"My phone"}' https://your-server/api/v2/miniflux/v1/api-keys
```

Copy the returned `token` into the client's API key field. It is shown once.
List keys with `GET /v1/api-keys` and revoke one with `DELETE /v1/api-keys/{id}`.
Changing your readeef password invalidates your keys. Key digests, category
IDs and custom feed titles are stored in the configured token database.

The emulator supports feed discovery, subscriptions, refresh, categories,
counters, entry sync, read and starred states, and full text extraction when
configured. A feed starts in its lowest-ID tag or in `Uncategorized`. Moving it
changes the primary tag and preserves other tags. **Deleting a category
unsubscribes you from its primary feeds.** Other users keep their subscriptions.

Entry search matches text in titles and descriptions. Publication time stands
in for creation time and the initial change time. With Miniflux enabled, readeef
records subsequent read and starred changes per user. Administration, sharing,
per-entry tags and third-party integrations are outside this emulator's scope.

"But I just want to try it"
===========================

    # Install the server in $GOPATH/.bin/
    go install github.com/urandom/readeef/cmd/readeef@latest
    # Run it using the default settings
    readeef server
    
The server will run on port 8080, and you may login using the user 'admin' and password 'admin', using SQLite (if CGO is enabled)
