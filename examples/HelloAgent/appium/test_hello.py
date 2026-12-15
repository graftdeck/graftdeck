#!/usr/bin/env python3
"""Run the HelloAgent tap counter and biometric unlock checks against Graftdeck's WebDriver gateway."""

import argparse
import os
import re
import sys
import time

from appium import webdriver
from appium.options.android import UiAutomator2Options
from appium.options.ios import XCUITestOptions
from appium.webdriver.client_config import AppiumClientConfig
from appium.webdriver.common.appiumby import AppiumBy
from selenium.common.exceptions import NoSuchElementException, StaleElementReferenceException, TimeoutException
from selenium.webdriver.support.ui import WebDriverWait

APP_ID = "dev.graftdeck.helloagent"
ANDROID_ACTIVITY = ".MainActivity"
CLIENT_TIMEOUT_S = 300
WAIT_TIMEOUT_S = 15


def gateway_url(raw_url: str) -> str:
    base = raw_url.rstrip("/")
    if base.endswith("/wd/hub"):
        return base
    return f"{base}/wd/hub"


def build_options(args: argparse.Namespace):
    if args.platform == "ios":
        options = XCUITestOptions()
        options.platform_name = "iOS"
        options.automation_name = "XCUITest"
        options.bundle_id = APP_ID
    else:
        options = UiAutomator2Options()
        options.platform_name = "Android"
        options.automation_name = "UiAutomator2"
        options.app_package = APP_ID
        options.app_activity = ANDROID_ACTIVITY

    options.new_command_timeout = CLIENT_TIMEOUT_S

    if args.device:
        options.device_name = args.device
    if args.platform_version:
        options.platform_version = args.platform_version

    if args.session:
        options.set_capability("graftdeck:session", args.session)
    elif args.app:
        options.app = args.app
    else:
        project = args.project or f"HelloAgent/{args.platform}"
        options.set_capability("graftdeck:project", project)

    return options


def screen_summary(driver: webdriver.Remote) -> str:
    """Which apps and texts are on screen, so a missing element says what was there instead."""
    try:
        source = driver.page_source
    except Exception as exc:  # the page source itself can fail; say so
        return f"page source unavailable ({str(exc).splitlines()[0][:120]})"
    packages = sorted(set(re.findall(r'package="([^"]+)"', source)))
    texts = [t for t in re.findall(r'(?:text|label)="([^"]+)"', source) if t.strip()][:12]
    return f"packages {packages}, texts {texts}"


def wait_for_element(driver: webdriver.Remote, by: str, locator: str):
    wait = WebDriverWait(
        driver,
        WAIT_TIMEOUT_S,
        ignored_exceptions=(NoSuchElementException, StaleElementReferenceException),
    )
    try:
        return wait.until(lambda d: d.find_element(by, locator))
    except TimeoutException as exc:
        raise AssertionError(f"{locator!r} did not appear in {WAIT_TIMEOUT_S} s; on screen: {screen_summary(driver)}") from exc


def wait_for_text(driver: webdriver.Remote, by: str, locator: str, expected: str, timeout: float = WAIT_TIMEOUT_S) -> str:
    last_text = ""

    def matches(d):
        nonlocal last_text
        last_text = d.find_element(by, locator).text
        return last_text == expected

    wait = WebDriverWait(
        driver,
        timeout,
        ignored_exceptions=(NoSuchElementException, StaleElementReferenceException),
    )
    try:
        wait.until(matches)
    except Exception as exc:
        raise AssertionError(
            f"Expected {locator!r} text to be {expected!r}, got {last_text!r}"
        ) from exc
    return last_text


def run_test(driver: webdriver.Remote, platform: str, skip_biometrics: bool = False) -> None:
    if platform == "ios":
        by = AppiumBy.ACCESSIBILITY_ID
        tap_id = "tap"
        status_id = "status"
        unlock_id = "unlock"
        lock_id = "lock"
    else:
        by = AppiumBy.ID
        tap_id = f"{APP_ID}:id/tap"
        status_id = f"{APP_ID}:id/status"
        unlock_id = f"{APP_ID}:id/unlock"
        lock_id = f"{APP_ID}:id/lock"

    tap_button = wait_for_element(driver, by, tap_id)
    for _ in range(3):
        tap_button.click()

    status_text = wait_for_text(driver, by, status_id, "Tapped 3 times")
    assert status_text == "Tapped 3 times"

    if skip_biometrics:
        # Fingerprints exist on Google's Android Emulator only (not Cuttlefish or physical phones).
        print("Biometric unlock skipped (GRAFTDECK_SKIP_BIOMETRICS=1).")
        return

    driver.execute_script("mobile: enrollBiometric", {"isEnabled": True})
    wait_for_element(driver, by, unlock_id).click()

    # A match answers the app's biometric prompt. On x86sim Graftdeck holds it until the Face ID prompt shows; the
    # Android prompt gets 2 s. If the app stays locked, send the match again; if the prompt ended with a failure (the
    # app shows "Failed ..."), tap unlock for a new prompt.
    deadline = time.time() + 45
    if platform != "ios":
        time.sleep(2)
    while True:
        if platform == "ios":
            driver.execute_script("mobile: sendBiometricMatch", {"type": "faceId", "match": True})
        else:
            driver.execute_script("mobile: fingerprint", {"fingerprintId": 1})
        try:
            lock_text = wait_for_text(driver, by, lock_id, "Unlocked", timeout=5)
            break
        except AssertionError as missed:
            if time.time() > deadline:
                raise
            if "Failed" in str(missed):
                print(f"The prompt ended with a failure ({missed}); tapping unlock again.")
                wait_for_element(driver, by, unlock_id).click()
                if platform != "ios":
                    time.sleep(2)
    assert lock_text == "Unlocked"


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Run HelloAgent tests via Graftdeck's WebDriver gateway.")
    parser.add_argument("platform", choices=["ios", "android"], help="Target platform")
    parser.add_argument("--project", default=os.environ.get("GRAFTDECK_PROJECT"), help="Server project folder")
    parser.add_argument("--app", default=os.environ.get("GRAFTDECK_APP"), help="Graftdeck upload ID")
    parser.add_argument("--session", default=os.environ.get("GRAFTDECK_SESSION"), help="Existing Graftdeck session ID")
    parser.add_argument("--device", default=os.environ.get("GRAFTDECK_DEVICE"), help="Device model name")
    parser.add_argument(
        "--platform-version",
        default=os.environ.get("GRAFTDECK_PLATFORM_VERSION"),
        help="OS version",
    )
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    raw_url = os.environ.get("GRAFTDECK_URL", "").strip()
    token = os.environ.get("GRAFTDECK_TOKEN", "").strip()
    if not raw_url or not token:
        print("Set GRAFTDECK_URL and GRAFTDECK_TOKEN before running this test.", file=sys.stderr)
        return 2

    server_url = gateway_url(raw_url)
    options = build_options(args)
    client_config = AppiumClientConfig(
        remote_server_addr=server_url,
        username="graftdeck",
        password=token,
        timeout=CLIENT_TIMEOUT_S,
    )

    driver = webdriver.Remote(
        command_executor=server_url,
        options=options,
        client_config=client_config,
    )
    try:
        session_url = driver.capabilities.get("graftdeck:sessionUrl")
        if session_url:
            print(f"Watch live: {session_url}")
        skip = os.environ.get("GRAFTDECK_SKIP_BIOMETRICS") == "1"
        run_test(driver, args.platform, skip)
        print(f"PASS ({args.platform}): tap counter{'' if skip else ' and biometric unlock'} verified.")
    finally:
        driver.quit()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
