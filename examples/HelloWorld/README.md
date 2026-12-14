# HelloWorld

This SwiftUI example opens to a large **Hello, World!** label. The example includes its Xcode project.

The sign-in form below the label lets you exercise typing and password fields in recorded tests. Enter a username and a nonempty password, then tap **Sign in** to check the welcome text.

Install an iOS runtime and the build SDK on your engine first. From the root of the Graftdeck repository, zip the
example directory.

```bash
cd examples
zip -r HelloWorld.zip HelloWorld
```

In Graftdeck, open **Devices › New device**, select **Upload**, choose `HelloWorld.zip`, and click **Open**.
Graftdeck builds, installs and launches the app. The live screen shows the label after the launch step completes.

From the command line on the Graftdeck machine, run this from the repository root.

```bash
graftdeck up -project "$PWD/examples/HelloWorld"
graftdeck run SESSION_ID
```

Replace `SESSION_ID` with the ID printed by `graftdeck up`. Open that session under **Devices** to see the app.
