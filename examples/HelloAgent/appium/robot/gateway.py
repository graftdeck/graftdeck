"""Open AppiumLibrary sessions without passing a credential URL through Robot's logs."""

import os
import re
import socket
from urllib.parse import urlsplit

from robot.api.deco import keyword
from robot.libraries.BuiltIn import BuiltIn


@keyword
def open_graftdeck_application(platform, **capabilities):
    panel = urlsplit(os.environ.get("GRAFTDECK_URL", "").strip())
    if panel.scheme not in ("http", "https") or not panel.hostname or panel.username is not None:
        raise ValueError("Set GRAFTDECK_URL to the panel URL without credentials.")
    token = os.environ.get("GRAFTDECK_TOKEN", "").strip()
    # Selenium 4.34's URL-based Basic auth uses the password verbatim.
    if not re.fullmatch(r"[A-Za-z0-9._~-]+", token):
        raise ValueError("Set GRAFTDECK_TOKEN to a Graftdeck personal or agent token.")

    path = panel.path.rstrip("/")
    if not path.endswith("/wd/hub"):
        path += "/wd/hub"
    remote_url = f"{panel.scheme}://graftdeck:{token}@{panel.netloc}{path}"
    if session := os.environ.get("GRAFTDECK_SESSION"):
        capabilities["graftdeck:session"] = session
    elif app := os.environ.get("GRAFTDECK_APP"):
        capabilities["appium:app"] = app
    else:
        capabilities["graftdeck:project"] = os.environ.get("GRAFTDECK_PROJECT") or f"HelloAgent/{platform}"
    if device := os.environ.get("GRAFTDECK_DEVICE"):
        capabilities["appium:deviceName"] = device
    if version := os.environ.get("GRAFTDECK_PLATFORM_VERSION"):
        capabilities["appium:platformVersion"] = version

    library = BuiltIn().get_library_instance("AppiumLibrary")
    previous_timeout = socket.getdefaulttimeout()
    # Open Application constructs AppiumClientConfig internally from the socket default.
    socket.setdefaulttimeout(300)
    try:
        library.open_application(remote_url, ignore_certificates=False, direct_connection=False, **capabilities)
    except Exception as error:
        message = str(error).replace(token, "<redacted>")
        raise RuntimeError(f"Open Application failed ({type(error).__name__}): {message}") from None
    finally:
        socket.setdefaulttimeout(previous_timeout)
