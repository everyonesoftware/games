import java.net.URI

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

fun gitText(vararg arguments: String): String? {
    val output = providers.exec {
        commandLine("git", *arguments)
        workingDir(rootProject.rootDir)
        isIgnoreExitValue = true
    }
    return if (output.result.get().exitValue == 0) output.standardOutput.asText.get().trim() else null
}

fun parseCommitCount(value: String): Int = requireNotNull(
    value.takeIf { it.matches(Regex("[1-9][0-9]*")) }
        ?.toIntOrNull()?.takeIf { it <= 2_100_000_000 },
) { "gamesCommitCount must be a canonical integer in 1..2100000000." }

val commitCount = providers.gradleProperty("gamesCommitCount").orNull?.let(::parseCommitCount) ?: run {
    val shallow = gitText("rev-parse", "--is-shallow-repository")
    require(shallow != "true") { "Games versioning requires full Git history or -PgamesCommitCount." }
    // Unborn or exported developer trees can still build debug APKs.
    if (shallow == null || gitText("rev-parse", "--verify", "HEAD") == null) 0
    else parseCommitCount(checkNotNull(gitText("rev-list", "--count", "HEAD")) { "Cannot count Games Git commits." })
}

val signingNames = listOf("GAMES_KEYSTORE_PATH", "GAMES_KEYSTORE_PASSWORD", "GAMES_KEY_ALIAS", "GAMES_KEY_PASSWORD")
val (releaseKeyPath, releaseStorePassword, releaseKeyAlias, releaseKeyPassword) =
    signingNames.map { providers.environmentVariable(it).orNull }
val signingValues = listOf(releaseKeyPath, releaseStorePassword, releaseKeyAlias, releaseKeyPassword)
val releaseSigningConfigured = signingValues.all { !it.isNullOrEmpty() }
require(signingValues.all { it.isNullOrEmpty() } || releaseSigningConfigured) {
    "Set all four GAMES release-signing variables, or none for debug builds."
}

fun discoveryFeed(property: String): String {
    val value = providers.gradleProperty(property).orElse("").get()
    if (value.isNotEmpty()) {
        val uri = URI(value)
        require(uri.scheme == "https" && uri.host != null && uri.rawUserInfo == null &&
            uri.rawQuery == null && uri.rawFragment == null && value.none { it == '"' || it == '\\' }) {
            "$property must be an HTTPS manifest URL without credentials, query or fragment"
        }
    }
    return "\"$value\""
}

android {
    namespace = "com.everyonesoftware.games"
    compileSdk = 36
    defaultConfig {
        applicationId = "com.everyonesoftware.games"
        minSdk = 26
        targetSdk = 36
        versionCode = commitCount.coerceAtLeast(1)
        versionName = "0.1.$commitCount"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    flavorDimensions += "device"
    productFlavors {
        create("phone") {
            dimension = "device"
            buildConfigField("boolean", "TV", "false")
            buildConfigField("String", "UPDATE_FEED", discoveryFeed("gamesPhoneUpdateFeed"))
        }
        create("tv") {
            dimension = "device"
            applicationIdSuffix = ".tv"
            buildConfigField("boolean", "TV", "true")
            buildConfigField("String", "UPDATE_FEED", discoveryFeed("gamesTvUpdateFeed"))
        }
    }
    signingConfigs {
        if (releaseSigningConfigured) {
            create("release") {
                storeFile = rootProject.file(requireNotNull(releaseKeyPath))
                storePassword = releaseStorePassword
                keyAlias = releaseKeyAlias
                keyPassword = releaseKeyPassword
            }
        }
    }
    buildTypes {
        debug { applicationIdSuffix = ".debug" }
        release {
            if (releaseSigningConfigured) signingConfig = signingConfigs.getByName("release")
        }
    }
    buildFeatures { buildConfig = true }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlin { jvmToolchain(21); compilerOptions { jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17) } }
}

val releaseKeyFile = releaseKeyPath?.let { rootProject.file(it) }
val validateReleaseSigning by tasks.registering {
    doLast {
        check(commitCount > 0) { "Games release builds require a positive Git commit count." }
        check(releaseSigningConfigured) { "Games release signing is required. Set ${signingNames.joinToString()}." }
        check(releaseKeyFile?.isFile == true) { "The Games release keystore file is missing." }
    }
}
tasks.matching { it.name == "prePhoneReleaseBuild" || it.name == "preTvReleaseBuild" }.configureEach {
    dependsOn(validateReleaseSigning)
}

dependencies {
    implementation("androidx.core:core-ktx:1.17.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.10.2")
    // Match the AndroidX collection runtime available to the pinned toolchain.
    implementation("androidx.collection:collection-jvm:1.5.0")
    implementation("androidx.activity:activity-ktx:1.11.0")
    implementation("androidx.lifecycle:lifecycle-viewmodel-ktx:2.9.4")
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.9.0")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    testImplementation("junit:junit:4.13.2")
    testImplementation("com.squareup.okhttp3:mockwebserver:4.12.0")
    testImplementation("com.squareup.okhttp3:okhttp-tls:4.12.0")
    testImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-test:1.10.2")
    androidTestImplementation("androidx.test.ext:junit:1.3.0")
    androidTestImplementation("androidx.test:runner:1.7.0")
}
