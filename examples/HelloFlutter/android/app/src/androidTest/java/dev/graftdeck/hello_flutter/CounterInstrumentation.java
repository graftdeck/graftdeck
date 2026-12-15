package dev.graftdeck.hello_flutter;

import androidx.test.platform.app.InstrumentationRegistry;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.junit.runners.Parameterized;
import pl.leancode.patrol.PatrolJUnitRunner;

@RunWith(Parameterized.class)
public class CounterInstrumentation {
    @Parameterized.Parameters(name = "{0}")
    public static Object[] discoverDartTests() {
        PatrolJUnitRunner runner = runner();
        runner.setUp(MainActivity.class);
        runner.waitForPatrolAppService();
        return runner.listDartTests();
    }

    private final String testName;

    public CounterInstrumentation(String testName) {
        this.testName = testName;
    }

    @Test
    public void runCounterTest() {
        runner().runDartTest(testName);
    }

    private static PatrolJUnitRunner runner() {
        return (PatrolJUnitRunner) InstrumentationRegistry.getInstrumentation();
    }
}
