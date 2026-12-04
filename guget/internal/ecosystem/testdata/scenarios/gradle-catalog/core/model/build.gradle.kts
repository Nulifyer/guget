plugins {
    kotlin("jvm")
}

dependencies {
    implementation(libs.gson)
    compileOnly(group = "org.projectlombok", name = "lombok", version = "1.18.30")
}
