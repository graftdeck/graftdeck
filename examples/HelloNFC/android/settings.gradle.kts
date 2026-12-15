pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositories {
        google()
        mavenCentral()
    }
}

rootProject.name = "HelloNFC"
include(":app")
includeBuild("../../../sdk/android/graftdeck-nfc") {
    dependencySubstitution {
        substitute(module("dev.graftdeck:graftdeck-nfc")).using(project(":"))
    }
}
