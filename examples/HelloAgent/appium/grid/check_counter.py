#!/usr/bin/env python3
"""Open HelloAgent through the Grid router and check the counter."""

import argparse
import os

from appium import webdriver
from appium.options.android import UiAutomator2Options
from appium.options.ios import XCUITestOptions
from appium.webdriver.client_config import AppiumClientConfig
from appium.webdriver.common.appiumby import AppiumBy
from selenium.webdriver.support import expected_conditions as conditions
from selenium.webdriver.support.ui import WebDriverWait

APP_ID = "dev.graftdeck.helloagent"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("platform", choices=("ios", "android"))
    args = parser.parse_args()
    grid_url = os.environ.get("GRID_URL", "http://127.0.0.1:4444")

    if args.platform == "ios":
        options = XCUITestOptions().load_capabilities({"appium:bundleId": APP_ID})
        tap = (AppiumBy.ACCESSIBILITY_ID, "tap")
        status = (AppiumBy.ACCESSIBILITY_ID, "status")
    else:
        options = UiAutomator2Options().load_capabilities({
            "appium:appPackage": APP_ID,
            "appium:appActivity": ".MainActivity",
        })
        tap = (AppiumBy.ID, f"{APP_ID}:id/tap")
        status = (AppiumBy.ID, f"{APP_ID}:id/status")

    if session := os.environ.get("GRAFTDECK_SESSION"):
        options.set_capability("graftdeck:session", session)
    elif app := os.environ.get("GRAFTDECK_APP"):
        options.app = app
    else:
        options.set_capability("graftdeck:project", os.environ.get("GRAFTDECK_PROJECT") or f"HelloAgent/{args.platform}")
    options.new_command_timeout = 300

    driver = webdriver.Remote(
        command_executor=grid_url,
        options=options,
        client_config=AppiumClientConfig(grid_url, timeout=300, direct_connection=False),
    )
    try:
        print("Watch live:", driver.capabilities["graftdeck:sessionUrl"])
        wait = WebDriverWait(driver, 15)
        wait.until(conditions.element_to_be_clickable(tap))
        for _ in range(3):
            driver.find_element(*tap).click()
        wait.until(lambda active: active.find_element(*status).text == "Tapped 3 times")
    finally:
        driver.quit()
    print(f"PASS ({args.platform}, Grid): Tapped 3 times")


if __name__ == "__main__":
    main()
