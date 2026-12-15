plugins {
    java
}

repositories {
    mavenCentral()
}

java {
    toolchain {
        languageVersion = JavaLanguageVersion.of(17)
    }
}

dependencies {
    testImplementation("io.appium:java-client:9.5.0")
    testImplementation(enforcedPlatform("org.seleniumhq.selenium:selenium-bom:4.34.0"))
    testImplementation(platform("org.junit:junit-bom:5.13.3"))
    testImplementation("org.junit.jupiter:junit-jupiter")
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

val platform = providers.gradleProperty("platform").orElse("ios")

tasks.test {
    useJUnitPlatform()
    systemProperty("platform", platform.get())
    // The result depends on an external device even if the source hasn't changed.
    outputs.upToDateWhen { false }
    testLogging.showStandardStreams = true
}
