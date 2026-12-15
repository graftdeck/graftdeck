#!/usr/bin/env python3
# Appium test exported by Graftdeck
# Note: 10:15:09 device_fill cannot be replayed yet: left out
# Install Appium-Python-Client 5 and set GRAFTDECK_URL and GRAFTDECK_TOKEN.
# Set GRAFTDECK_SESSION to attach, GRAFTDECK_PROJECT to build a project,
# or GRAFTDECK_APP to install a Graftdeck upload. The first set value wins.
# Set the recorded variables in your environment: PASSWORD, URL.

import os
import time

from appium import webdriver
from appium.options.common import AppiumOptions
from appium.webdriver.client_config import AppiumClientConfig
from appium.webdriver.common.appiumby import AppiumBy
from selenium.common.exceptions import StaleElementReferenceException, TimeoutException
from selenium.webdriver.support.ui import WebDriverWait


def wait(driver, timeout=15):
    return WebDriverWait(driver, timeout, ignored_exceptions=(StaleElementReferenceException,))


def locate(driver, by, selector, *fallbacks):
    for method, query in ((by, selector), *fallbacks):
        found = driver.find_elements(method, query)
        if found:
            return found
    return []


def find(driver, by, selector, *fallbacks):
    return wait(driver).until(lambda d: locate(d, by, selector, *fallbacks), repr(selector))[0]


def matches(driver, by, selector, *fallbacks, absent=False, count=None,
            label=None, value=None, contains=None, enabled=None, selected=None, focused=None):
    def meets(element):
        if label is not None or value is not None or contains is not None:
            text = element.text
            native_label = ""
            if label is not None or contains is not None:
                attr = "content-desc" if driver.capabilities["platformName"].lower() == "android" else "label"
                native_label = element.get_attribute(attr) or ""
            if label is not None and label not in (text, native_label):
                return False
            if value is not None and value != text:
                return False
            if contains is not None and contains not in text and contains not in native_label:
                return False
        if enabled is not None and (element.get_attribute("enabled") == "true") != enabled:
            return False
        if selected is not None:
            is_selected = element.get_attribute("selected") == "true"
            if not is_selected and driver.capabilities["platformName"].lower() == "android":
                is_selected = element.get_attribute("checked") == "true"
            if is_selected != selected:
                return False
        return focused is None or (element.get_attribute("focused") == "true") == focused

    matched = sum(meets(element) for element in locate(driver, by, selector, *fallbacks))
    if absent:
        return matched == 0
    if count is not None:
        return matched == count
    return matched > 0


def match_biometric(driver, command, args, changed=None):
    if changed is None or changed(driver):
        before = driver.page_source
        changed = lambda d: d.page_source != before

    def send_match(d):
        # Give the prompt time to appear. The first match can be dropped.
        time.sleep(1)
        d.execute_script(command, args)
        try:
            return wait(d, 5).until(changed)
        except TimeoutException:
            return False

    wait(driver, 30).until(send_match, "The app did not change after a biometric match")


def swipe_android(driver, direction, distance, element_id):
    area = {"elementId": element_id}
    if element_id is None:
        # The gateway proxies to the on-device server, which exposes this size route.
        driver.command_executor.add_command("nativeWindowSize", "GET", "/session/$sessionId/window/current/size")
        size = driver.execute("nativeWindowSize")["value"]
        area = {"left": 0, "top": 0, "width": size["width"], "height": size["height"]}
    # swipeGesture accepts at most one screen per swipe.
    while distance > 0:
        driver.execute_script("mobile: swipeGesture", {**area, "direction": direction, "percent": min(distance, 1)})
        distance -= 1


def main():
    server_url = os.environ["GRAFTDECK_URL"].rstrip("/")
    if not server_url.endswith("/wd/hub"):
        server_url += "/wd/hub"
    options = AppiumOptions().load_capabilities({
        "platformName": "Android",
        "appium:automationName": "UiAutomator2",
        "appium:appPackage": "com.example.shop",
        "appium:newCommandTimeout": 300,
    })
    for name, capability in (
        ("GRAFTDECK_SESSION", "graftdeck:session"),
        ("GRAFTDECK_PROJECT", "graftdeck:project"),
        ("GRAFTDECK_APP", "graftdeck:upload"),
    ):
        if value := os.environ.get(name):
            options.set_capability(capability, value)
            break
    else:
        raise SystemExit("Set GRAFTDECK_SESSION, GRAFTDECK_PROJECT or GRAFTDECK_APP.")
    client_config = AppiumClientConfig(
        remote_server_addr=server_url, username="graftdeck",
        password=os.environ["GRAFTDECK_TOKEN"], timeout=300,
    )
    driver = webdriver.Remote(command_executor=server_url, options=options, client_config=client_config)
    try:
        run_test(driver)
    finally:
        driver.quit()


def run_test(driver):
    driver.terminate_app("com.example.shop")
    driver.activate_app("com.example.shop")
    find(driver, AppiumBy.ID, "com.example.shop:id/login").click()
    field = find(driver, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Email\")", (AppiumBy.XPATH, "//*[@content-desc='Email']"))
    field.click()
    field.clear()
    field.send_keys("me@example.com")
    field = wait(driver).until(lambda d: d.switch_to.active_element)
    field.send_keys(os.environ["PASSWORD"])
    driver.press_keycode(66)
    find(driver, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Pay $5.00 (1 item) \\\"now\\\"?\")", (AppiumBy.XPATH, "//*[@content-desc='Pay $5.00 (1 item) \"now\"?']")).click()
    find(driver, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().textStartsWith(\"Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long Long \")").click()
    driver.tap([(120, 641)])
    rect = find(driver, AppiumBy.ID, "com.example.cart").rect
    driver.tap([(int(rect["x"] + rect["width"] / 2), int(rect["y"] + rect["height"] / 2))], 800)
    rect = find(driver, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Item 1\")", (AppiumBy.XPATH, "//*[@content-desc='Item 1']"), (AppiumBy.XPATH, "//*[starts-with(@text,'Item 1') or starts-with(@content-desc,'Item 1')]"), (AppiumBy.XPATH, "//*[contains(@text,'Item 1') or contains(@content-desc,'Item 1')]")).rect
    driver.tap([(int(rect["x"] + rect["width"] / 2), int(rect["y"] + rect["height"] / 2))], 800)
    # Step 10 (key) not exported: no Appium export for this action
    # Step 11 (key) not exported: no Appium export for this action
    # Step 12 (key) not exported: no Appium export for this action
    driver.press_keycode(4)
    swipe_android(driver, "left", 0.4, None)
    driver.swipe(10, 500, 10, 100, 300)
    # Step 16 (swipe) not exported: the gesture has no Appium swipe direction
    swipe_android(driver, "up", 0.5, None)
    swipe_android(driver, "down", 0.5, None)
    # Step 19 (scroll_to) not exported: no Appium export for this action
    wait(driver, 20).until(lambda d: matches(d, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Welcome\")", (AppiumBy.XPATH, "//*[@content-desc='Welcome']"), (AppiumBy.XPATH, "//*[starts-with(@text,'Welcome') or starts-with(@content-desc,'Welcome')]"), (AppiumBy.XPATH, "//*[contains(@text,'Welcome') or contains(@content-desc,'Welcome')]")), "Recorded step 20 (wait_for)")
    wait(driver, 3).until(lambda d: matches(d, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Loading\")", (AppiumBy.XPATH, "//*[@content-desc='Loading']"), (AppiumBy.XPATH, "//*[starts-with(@text,'Loading') or starts-with(@content-desc,'Loading')]"), (AppiumBy.XPATH, "//*[contains(@text,'Loading') or contains(@content-desc,'Loading')]"), absent=True), "Recorded step 21 (wait_for)")
    wait(driver, 0).until(lambda d: matches(d, AppiumBy.ID, "total", enabled=True), "Recorded step 22 (expect)")
    wait(driver, 0).until(lambda d: matches(d, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Error\")", (AppiumBy.XPATH, "//*[@content-desc='Error']"), (AppiumBy.XPATH, "//*[starts-with(@text,'Error') or starts-with(@content-desc,'Error')]"), (AppiumBy.XPATH, "//*[contains(@text,'Error') or contains(@content-desc,'Error')]"), absent=True), "Recorded step 23 (expect)")
    wait(driver, 0).until(lambda d: matches(d, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Total\")", (AppiumBy.XPATH, "//*[@content-desc='Total']"), (AppiumBy.XPATH, "//*[starts-with(@text,'Total') or starts-with(@content-desc,'Total')]"), (AppiumBy.XPATH, "//*[contains(@text,'Total') or contains(@content-desc,'Total')]"), contains="$42"), "Recorded step 24 (expect)")
    # Step 25 (wait) not exported: no Appium export for this action
    driver.get(os.environ["URL"])
    driver.get("shop://cart?item=3")
    find(driver, AppiumBy.XPATH, "//*[@name='unlock']").click()
    driver.execute_script("mobile: enrollBiometric", {"isEnabled": True})
    find(driver, AppiumBy.ANDROID_UIAUTOMATOR, "new UiSelector().text(\"Unlock\")", (AppiumBy.XPATH, "//*[@content-desc='Unlock']"), (AppiumBy.XPATH, "//*[starts-with(@text,'Unlock') or starts-with(@content-desc,'Unlock')]"), (AppiumBy.XPATH, "//*[contains(@text,'Unlock') or contains(@content-desc,'Unlock')]")).click()
    driver.execute_script("mobile: fingerprint", {"fingerprintId": 2})
    match_biometric(driver, "mobile: fingerprint", {"fingerprintId": 1}, lambda d: matches(d, AppiumBy.ID, "lock", value="Unlocked"))
    wait(driver, 5).until(lambda d: matches(d, AppiumBy.ID, "lock", value="Unlocked"), "Recorded step 33 (expect)")
    if not driver.get_screenshot_as_file("screenshot-034.png"):
        raise OSError("Could not save screenshot-034.png")
    driver.execute_script("mobile: enrollBiometric", {"isEnabled": False})
    driver.terminate_app("com.example.shop")
    driver.terminate_app("com.apple.mobilesafari")


if __name__ == "__main__":
    main()
