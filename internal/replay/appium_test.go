package replay

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func appiumGoldenScript(platform string) Script {
	s := goldenScript()
	kind := "face"
	if platform == "android" {
		s.Backend, s.Device = "android", "Pixel 8"
		s.Steps[1].Element.ID = s.AppID + ":id/login"
		s.Steps[12].Args["button"] = "back"
		kind = "touch"
	}
	terminate, terminateOther := s.Steps[len(s.Steps)-2], s.Steps[len(s.Steps)-1]
	s.Steps = append(s.Steps[:len(s.Steps)-2], []Step{
		{Action: "tap", Element: &Element{Arg: "target", XPath: "//*[@name='unlock']"}},
		{Action: "sim_biometric", Args: map[string]any{"action": "enroll", "kind": kind}},
		{Action: "tap", Args: map[string]any{"target": "Unlock"}},
		{Action: "sim_biometric", Args: map[string]any{"action": "nomatch", "kind": kind}},
		{Action: "sim_biometric", Args: map[string]any{"action": "match", "kind": kind}},
		{Action: "expect", Args: map[string]any{"target": "id:lock", "value": "Unlocked", "timeout": 5.0}},
		{Action: "screenshot"},
		{Action: "sim_biometric", Args: map[string]any{"action": "unenroll", "kind": kind}},
		terminate,
		terminateOther,
	}...)
	return s
}

func TestAppiumMatchesGoldenFiles(t *testing.T) {
	for _, platform := range []string{"ios", "android"} {
		t.Run(platform, func(t *testing.T) {
			got, err := Appium(appiumGoldenScript(platform))
			if err != nil {
				t.Fatal(err)
			}
			golden := filepath.Join("testdata", platform+".appium.py")
			if os.Getenv("GRAFTDECK_UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("Appium test differs from %s:\n%s", golden, got)
			}
			t.Run("py_compile", func(t *testing.T) {
				runAppiumPython(t, got, "-m", "py_compile")
			})
		})
	}
}

func runAppiumPython(t *testing.T, script []byte, args ...string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not on PATH")
	}
	path := filepath.Join(t.TempDir(), "test.appium.py")
	if err := os.WriteFile(path, script, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, python, append(args, path)...).CombinedOutput(); err != nil {
		t.Fatalf("python3 %s: %v\n%s", args[0], err, output)
	}
}

func TestAppiumNeedsAnAppAndCompilesCommentOnlyScripts(t *testing.T) {
	if _, err := Appium(Script{}); err == nil || !strings.Contains(err.Error(), "app ID") {
		t.Fatalf("Appium export without an app ID: %v", err)
	}
	got, err := Appium(Script{AppID: "com.example", Steps: []Step{
		{Action: "unhandled\nprint('injected')\x00", Note: "\x00"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "not exported") {
		t.Fatalf("missing note for skipped step:\n%s", got)
	}
	runAppiumPython(t, got, "-m", "py_compile")
}

func TestAppiumRunsBiometricRetryAndQuitsOnFailure(t *testing.T) {
	s := Script{AppID: "com.example", Backend: "x86sim", Steps: []Step{
		{Action: "type", Args: map[string]any{"text": "a\x00\n\"'👆 ${PASSWORD}+${HOME}"}, Vars: []string{"PASSWORD"}},
		{Action: "sim_biometric", Args: map[string]any{"action": "match", "kind": "touch"}},
		{Action: "expect", Args: map[string]any{"target": "id:lock", "value": "Unlocked"}},
		{Action: "expect", Args: map[string]any{"target": "id:lock", "contains": "never present"}},
	}}
	got, err := Appium(s)
	if err != nil {
		t.Fatal(err)
	}
	runAppiumPython(t, got, "-c", appiumRuntimeLoader+appiumRuntimeTest)
}

func TestAppiumAndroidUsesUiAutomator2SwipeBoundsAndText(t *testing.T) {
	s := Script{AppID: "com.example", Backend: "android", Steps: []Step{
		{Action: "swipe", Args: map[string]any{"direction": "right"}},
		{Action: "scroll", Args: map[string]any{"direction": "down", "amount": 1.5}},
		{Action: "expect", Args: map[string]any{"target": "Total", "contains": "$42"}},
	}}
	got, err := Appium(s)
	if err != nil {
		t.Fatal(err)
	}
	runAppiumPython(t, got, "-c", appiumRuntimeLoader+`
class Driver:
    def __init__(self):
        self.command_executor = self
        self.calls = []
        self.command = None
        self.capabilities = {"platformName": "Android"}
        self.text = "Total: $42"

    def add_command(self, name, method, url):
        assert method == "GET" and url == "/session/$sessionId/window/current/size"
        self.command = name

    def execute(self, name):
        assert self.command == name
        return {"value": {"width": 1080, "height": 1920}}

    def execute_script(self, name, args):
        assert name == "mobile: swipeGesture"
        assert (args["left"], args["top"], args["width"], args["height"]) == (0, 0, 1080, 1920)
        self.calls.append((args["direction"], args["percent"]))

    def find_elements(self, by, selector):
        if by == "-android uiautomator":
            assert selector == 'new UiSelector().text("Total")'
            return []
        assert by == "xpath"
        return [self] if selector.startswith("//*[starts-with(@text,'Total')") else []

    def get_attribute(self, name):
        assert name == "content-desc"
        return None

driver = Driver()
def wait(driver, timeout):
    assert timeout == 0
    def until(predicate, message):
        assert predicate(driver), message
    return SimpleNamespace(until=until)

namespace = load(AppiumBy=SimpleNamespace(ANDROID_UIAUTOMATOR="-android uiautomator", XPATH="xpath"))
namespace["wait"] = wait
namespace["run_test"](driver)
assert driver.calls == [("right", 0.4), ("up", 1), ("up", 0.5)], driver.calls
`)
}

// Execute the emitted Python against a driver double without requiring Appium or a live device.
const appiumRuntimeLoader = `
import ast
import os
import sys
from pathlib import Path
from types import SimpleNamespace

def load(**namespace):
    source = Path(sys.argv[1])
    tree = ast.parse(source.read_text(encoding="utf-8"))
    tree.body = [node for node in tree.body if not isinstance(node, (ast.Import, ast.ImportFrom))]
    namespace.update(__name__="exported_test", os=os, time=SimpleNamespace(sleep=lambda seconds: None))
    exec(compile(tree, str(source), "exec"), namespace)
    return namespace
`

const appiumRuntimeTest = `
class TimeoutException(Exception):
    pass

class WebDriverWait:
    def __init__(self, driver, timeout, **kwargs):
        self.driver = driver
        self.attempts = 2 if timeout else 1

    def until(self, predicate, message=""):
        for _ in range(self.attempts):
            result = predicate(self.driver)
            if result:
                return result
        raise TimeoutException(message)

class AppiumOptions(dict):
    def load_capabilities(self, capabilities):
        self.update(capabilities)
        return self

    def set_capability(self, key, value):
        self[key] = value

class Driver:
    def __init__(self):
        self.capabilities = {"platformName": "iOS"}
        self.switch_to = SimpleNamespace(active_element=self)
        self.matches = 0
        self.closed = False
        self.typed = None

    @property
    def text(self):
        return "Unlocked" if self.matches == 2 else "Locked"

    def execute_script(self, command, args):
        assert (command, args) == ("mobile: sendBiometricMatch", {"type": "touchId", "match": True})
        self.matches += 1

    def find_elements(self, by, selector):
        assert (by, selector) == ("accessibility id", "lock")
        return [self]

    def get_attribute(self, name):
        assert name == "label"
        return self.text

    def send_keys(self, text):
        self.typed = text

    def quit(self):
        self.closed = True

connections = []
def remote(command_executor, options, client_config):
    assert command_executor == "http://example.test/wd/hub"
    assert vars(client_config) == {
        "remote_server_addr": command_executor, "username": "graftdeck",
        "password": "token-value", "timeout": 300,
    }
    driver = Driver()
    connections.append((driver, options))
    return driver

namespace = load(**{
    "webdriver": SimpleNamespace(Remote=remote), "AppiumOptions": AppiumOptions,
    "AppiumClientConfig": SimpleNamespace, "WebDriverWait": WebDriverWait,
    "AppiumBy": SimpleNamespace(ACCESSIBILITY_ID="accessibility id"),
    "StaleElementReferenceException": type("StaleElementReferenceException", (Exception,), {}),
    "TimeoutException": TimeoutException,
})

os.environ.update(GRAFTDECK_URL="http://example.test/", GRAFTDECK_TOKEN="token-value",
                  GRAFTDECK_SESSION="session-id", GRAFTDECK_PROJECT="project-dir",
                  GRAFTDECK_APP="upload-id", PASSWORD="secret-value")
for env, cap in [
    ("GRAFTDECK_SESSION", "graftdeck:session"),
    ("GRAFTDECK_PROJECT", "graftdeck:project"),
    ("GRAFTDECK_APP", "graftdeck:upload"),
]:
    try:
        namespace["main"]()
    except TimeoutException as error:
        assert str(error) == "Recorded step 4 (expect)", error
    else:
        raise AssertionError("the last assertion passed")
    driver, options = connections[-1]
    assert options == {
        "platformName": "iOS", "appium:automationName": "XCUITest", "appium:bundleId": "com.example",
        "appium:newCommandTimeout": 300, cap: os.environ.pop(env),
    }, options
    assert driver.matches == 2 and driver.closed
    assert driver.typed == "a\x00\n\"'👆 secret-value+${HOME}", driver.typed
    os.environ["GRAFTDECK_URL"] = "http://example.test/wd/hub/"
`

// A match sent again because the first was dropped folds into the first (match_biometric resends until the app
// changes); a launch starts the app afresh (live on the Windows test PC, 15 Dec 2026: an attached run with four
// recorded matches timed out on the second).
func TestAppiumFoldsRepeatedMatchesAndRestartsTheApp(t *testing.T) {
	match := Step{Action: "sim_biometric", Args: map[string]any{"action": "match", "kind": "face"}}
	got, err := Appium(Script{AppID: "dev.example", Backend: "x86sim", Steps: []Step{
		{Action: "launch", Args: map[string]any{"bundle_id": "dev.example"}},
		{Action: "sim_biometric", Args: map[string]any{"action": "enroll", "kind": "face"}},
		match, match, match,
		{Action: "sim_biometric", Args: map[string]any{"action": "nomatch", "kind": "face"}},
		match,
	}})
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if n := strings.Count(text, "\n    match_biometric(driver,"); n != 2 {
		t.Errorf("%d match_biometric calls, want 2 (the repeats folded, the one after nomatch kept):\n%s", n, text)
	}
	if strings.Count(text, "folded into the previous one") != 2 {
		t.Errorf("the folded steps are not named:\n%s", text)
	}
	restart := `driver.terminate_app("dev.example")` + "\n    " + `driver.activate_app("dev.example")`
	if !strings.Contains(text, restart) {
		t.Errorf("the launch does not start the app afresh:\n%s", text)
	}
}
