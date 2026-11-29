package com.beam.tv

import android.annotation.SuppressLint
import android.content.pm.ApplicationInfo
import android.graphics.Color
import android.os.Bundle
import android.view.WindowManager
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.appcompat.app.AppCompatActivity

class MainActivity : AppCompatActivity() {

    // Where the Beam server is.
    // In the emulator, 10.0.2.2 means "the computer the emulator runs on".
    private val serverUrl = "http://10.0.2.2:8080/tv.html"

    private lateinit var webView: WebView

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        // Keep the TV from going to sleep while Beam is open.
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)

        // While developing, let Chrome on the laptop inspect this WebView (chrome://inspect).
        if (applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE != 0) {
            WebView.setWebContentsDebuggingEnabled(true)
        }

        // A WebView is a browser without buttons or an address bar.
        webView = WebView(this)
        webView.setBackgroundColor(Color.BLACK)
        webView.webViewClient = WebViewClient()                // open every page inside the app, never in a separate browser
        webView.settings.javaScriptEnabled = true              // tv.html needs JavaScript
        webView.settings.mediaPlaybackRequiresUserGesture = false  // let video (and sound) start by itself
        webView.settings.cacheMode = WebSettings.LOAD_NO_CACHE     // always load the newest page from the server
        setContentView(webView)

        webView.loadUrl(serverUrl)
    }

    override fun onDestroy() {
        webView.destroy()
        super.onDestroy()
    }
}
