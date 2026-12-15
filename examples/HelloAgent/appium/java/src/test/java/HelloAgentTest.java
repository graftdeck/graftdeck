import io.appium.java_client.AppiumBy;
import io.appium.java_client.AppiumClientConfig;
import io.appium.java_client.AppiumDriver;
import io.appium.java_client.android.AndroidDriver;
import io.appium.java_client.android.options.UiAutomator2Options;
import io.appium.java_client.ios.IOSDriver;
import io.appium.java_client.ios.options.XCUITestOptions;
import io.appium.java_client.remote.options.BaseOptions;
import java.net.URI;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.openqa.selenium.By;
import org.openqa.selenium.OutputType;
import org.openqa.selenium.TimeoutException;
import org.openqa.selenium.support.ui.ExpectedConditions;
import org.openqa.selenium.support.ui.WebDriverWait;

import static org.junit.jupiter.api.Assertions.assertTrue;

class HelloAgentTest {
    private static final String APP_ID = "dev.graftdeck.helloagent";
    private static final Duration HTTP_TIMEOUT = Duration.ofMinutes(5);
    private static final Duration UI_TIMEOUT = Duration.ofSeconds(15);

    @Test
    void helloAgent() throws Exception {
        String platform = System.getProperty("platform");
        boolean ios = switch (platform) {
            case "ios" -> true;
            case "android" -> false;
            default -> throw new IllegalArgumentException("Use -Pplatform=ios or -Pplatform=android.");
        };
        String url = requiredEnv("GRAFTDECK_URL").replaceAll("/+$", "");
        if (!url.endsWith("/wd/hub")) {
            url += "/wd/hub";
        }
        String token = requiredEnv("GRAFTDECK_TOKEN");
        AppiumClientConfig config = AppiumClientConfig.defaultConfig()
                .baseUri(URI.create(url))
                .readTimeout(HTTP_TIMEOUT)
                .withFilter(next -> request -> {
                    request.setHeader("Authorization", "Bearer " + token);
                    return next.execute(request);
                });

        AppiumDriver driver;
        if (ios) {
            XCUITestOptions options = new XCUITestOptions().setBundleId(APP_ID);
            configure(options, platform);
            driver = new IOSDriver(config, options);
        } else {
            UiAutomator2Options options = new UiAutomator2Options()
                    .setAppPackage(APP_ID)
                    .setAppActivity(".MainActivity");
            configure(options, platform);
            driver = new AndroidDriver(config, options);
        }

        boolean skipBiometrics = !ios && "1".equals(System.getenv("GRAFTDECK_SKIP_BIOMETRICS"));
        try {
            System.out.println("Watch live: " + driver.getCapabilities().getCapability("graftdeck:sessionUrl"));
            WebDriverWait wait = new WebDriverWait(driver, UI_TIMEOUT);
            By tap = locator(ios, "tap");
            wait.until(ExpectedConditions.elementToBeClickable(tap));
            for (int i = 0; i < 3; i++) {
                driver.findElement(tap).click();
            }
            wait.until(ExpectedConditions.textToBe(locator(ios, "status"), "Tapped 3 times"));

            if (skipBiometrics) {
                System.out.println("SKIP (android): fingerprint simulation disabled for this engine.");
            } else {
                verifyBiometrics(driver, ios, wait);
            }

            String source = driver.getPageSource();
            byte[] screenshot = driver.getScreenshotAs(OutputType.BYTES);
            assertTrue(source != null && !source.isBlank(), "Expected page source");
            assertTrue(screenshot.length > 0, "Expected a screenshot");
            Path output = Files.createDirectories(Path.of("build", "artifacts", platform));
            Files.writeString(output.resolve("source.xml"), source);
            Files.write(output.resolve("screenshot.png"), screenshot);
        } finally {
            driver.quit();
        }

        System.out.printf("PASS (%s): Tapped 3 times%s. Saved source.xml and screenshot.png.%n",
                platform, skipBiometrics ? "" : " and Unlocked");
    }

    private static void configure(BaseOptions<?> options, String platform) {
        options.setCapability("appium:newCommandTimeout", HTTP_TIMEOUT.toSeconds());
        optionalCapability(options, "appium:deviceName", "GRAFTDECK_DEVICE");
        optionalCapability(options, "appium:platformVersion", "GRAFTDECK_PLATFORM_VERSION");

        String session = System.getenv("GRAFTDECK_SESSION");
        String app = System.getenv("GRAFTDECK_APP");
        if (session != null && !session.isBlank()) {
            options.setCapability("graftdeck:session", session);
        } else if (app != null && !app.isBlank()) {
            options.setCapability("appium:app", app);
        } else {
            options.setCapability("graftdeck:project",
                    System.getenv().getOrDefault("GRAFTDECK_PROJECT", "HelloAgent/" + platform));
        }
    }

    private static void optionalCapability(BaseOptions<?> options, String capability, String env) {
        String value = System.getenv(env);
        if (value != null && !value.isBlank()) {
            options.setCapability(capability, value);
        }
    }

    private static void verifyBiometrics(AppiumDriver driver, boolean ios, WebDriverWait wait)
            throws InterruptedException {
        driver.executeScript("mobile: enrollBiometric", Map.of("isEnabled", true));
        wait.until(ExpectedConditions.elementToBeClickable(locator(ios, "unlock"))).click();
        // Give the prompt time to appear. WebDriverAgent can drop the first match.
        Thread.sleep(2000);
        for (int attempt = 1; ; attempt++) {
            if (ios) {
                String type = System.getenv().getOrDefault("GRAFTDECK_IOS_BIOMETRIC", "faceId");
                driver.executeScript("mobile: sendBiometricMatch", Map.of("type", type, "match", true));
            } else {
                driver.executeScript("mobile: fingerprint", Map.of("fingerprintId", 1));
            }
            try {
                new WebDriverWait(driver, Duration.ofSeconds(5))
                        .until(ExpectedConditions.textToBe(locator(ios, "lock"), "Unlocked"));
                return;
            } catch (TimeoutException e) {
                if (attempt == 6) {
                    throw e;
                }
            }
        }
    }

    private static By locator(boolean ios, String id) {
        return ios ? AppiumBy.accessibilityId(id) : AppiumBy.id(APP_ID + ":id/" + id);
    }

    private static String requiredEnv(String name) {
        String value = System.getenv(name);
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException("Set " + name + " before running this test.");
        }
        return value.trim();
    }
}
