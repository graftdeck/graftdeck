# HelloAgent through Selenium Grid 4

Use JDK 17 or 21, Python 3.9–3.13 with `python -m pip install -r requirements.txt`, and [selenium-server-4.34.0.jar](https://github.com/SeleniumHQ/selenium/releases/download/selenium-4.34.0/selenium-server-4.34.0.jar). Run on one machine. Copy `node.toml` to the ignored `node.local.toml` and replace `YOUR_PANEL` (host and optional port) and `YOUR_TOKEN` (Graftdeck developer or admin token). Keep the local file and node logs private since relay errors can include the upstream URL.

Run each command from this directory in its own terminal. Replace `android` with `ios` for iOS, and set `GRAFTDECK_PROJECT`, `GRAFTDECK_APP` or `GRAFTDECK_SESSION` in the test terminal if needed.

```sh
java -jar selenium-server-4.34.0.jar hub --host 127.0.0.1
java "-Dwebdriver.http.factory=jdk-http-client" -jar selenium-server-4.34.0.jar node --config node.local.toml --hub http://127.0.0.1:4444
python check_counter.py android
```

Success prints the Graftdeck watch URL and `PASS (android, Grid): Tapped 3 times` after the session quits.

Grid 4.34.0 builds a fresh upstream `POST /session`, so a client Bearer header sent to the hub cannot authenticate session creation. The relay settings expose the service URL and have no upstream header setting. The direct URL supplies Basic credentials to Selenium's JDK HTTP client, which can answer Graftdeck's `WWW-Authenticate: Basic` challenge and reuse the same HTTP client for session commands. If an intermediary strips the challenge or requires Bearer, point `relay.url` at a private reverse proxy that adds `Authorization: Bearer <token>` to every upstream request, including `POST /session` and `DELETE /session/{id}`. Grid's Router username and password protect the hub's incoming connection. [Grid relay options](https://www.selenium.dev/documentation/grid/configuration/cli_options/#relay) · [4.34.0 RelaySessionFactory.java](https://github.com/SeleniumHQ/selenium/blob/selenium-4.34.0/java/src/org/openqa/selenium/grid/node/relay/RelaySessionFactory.java#L157-L198) · [4.34.0 JdkHttpClient.java](https://github.com/SeleniumHQ/selenium/blob/selenium-4.34.0/java/src/org/openqa/selenium/remote/http/jdk/JdkHttpClient.java#L101-L129)
