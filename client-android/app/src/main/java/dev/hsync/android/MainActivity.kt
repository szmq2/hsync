package dev.hsync.android

import android.os.Bundle
import android.view.Gravity
import android.widget.TextView
import androidx.appcompat.app.AppCompatActivity

class MainActivity : AppCompatActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(
            TextView(this).apply {
                text = "hsync M0\n同步功能待实现"
                gravity = Gravity.CENTER
                textSize = 18f
            }
        )
    }
}
