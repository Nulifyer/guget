plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
}

android {
    namespace = "com.example.demo"
    compileSdk = 34
}

val lifecycleVersion = "2.7.0"

dependencies {
    implementation(project(":core:data"))
    implementation(libs.androidx.core.ktx)
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.ui)
    implementation(libs.bundles.network)
    implementation("androidx.lifecycle:lifecycle-runtime-ktx:$lifecycleVersion")
    implementation("com.jakewharton.timber:timber:5.0.1")
    implementation("io.coil-kt:coil:${property("coilVersion")}")
    implementation("com.github.bumptech.glide:glide:4.+")
    testImplementation(libs.junit)
    androidTestImplementation("androidx.test.ext:junit:1.1.5")
}
