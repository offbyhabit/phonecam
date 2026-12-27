-keep class dev.phonecam.app.model.** { *; }

# OkHttp optional platform TLS classes ignored under R8
-dontwarn okhttp3.**
-dontwarn okio.**
-dontwarn javax.annotation.**
-dontwarn org.conscrypt.**
-dontwarn org.bouncycastle.**
-dontwarn org.openjsse.**
