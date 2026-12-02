plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

// The workflow always sets these (the key you stored as a secret, or a throwaway one).
val keystorePath: String? = System.getenv("KEYSTORE_FILE")

android {
    namespace = "app.goondvr.remote"
    compileSdk = 34

    defaultConfig {
        applicationId = "app.goondvr.remote"
        minSdk = 26
        targetSdk = 34
        versionCode = System.getenv("GITHUB_RUN_NUMBER")?.toIntOrNull() ?: 1
        versionName = "1.0.0"
    }

    signingConfigs {
        create("release") {
            if (keystorePath != null) {
                storeFile = file(keystorePath)
                storePassword = System.getenv("KEYSTORE_PASSWORD")
                keyAlias = System.getenv("KEY_ALIAS") ?: "goondvr"
                keyPassword = System.getenv("KEYSTORE_PASSWORD")
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            signingConfig = signingConfigs.getByName("release")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
    lint {
        // The APK must not depend on lint opinions.
        checkReleaseBuilds = false
        abortOnError = false
    }
}
