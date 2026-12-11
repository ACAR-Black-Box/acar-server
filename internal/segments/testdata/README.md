# Segment scellé par l'app

`app-segment.bin` est un Segment scellé par le module `recording-format` de acar-app (commit 4d2ec92), avec la clé de développement de ce dépôt-là, publique : `development-private-key.hex` en est une copie (`tools/dev-key/` de acar-app). Son contenu clair est `app-segment.mp4`, une image noire de 16×16 faite avec :

    ffmpeg -f lavfi -i color=c=black:s=16x16:d=0.04:r=25 -c:v libx264 -pix_fmt yuv420p -movflags +faststart -an app-segment.mp4

Son en-tête : Enregistrement `5f0c8a52-3d6e-4b1a-9c27-8e4f1d2b6a90`, Segment 7, capture commencée à 1772355614250 ms Unix, mode Vidéo.

## Le régénérer

Après un changement du format dans l'app, dans un clone de acar-app, ajouter à `tools/` ce programme et une tâche qui le lance, puis copier ici sa sortie (et mettre à jour l'en-tête attendu dans `segments_test.go` si besoin) :

```kotlin
// tools/src/main/kotlin/io/github/acar_black_box/tools/SealFixture.kt
package io.github.acar_black_box.tools

import com.google.crypto.tink.subtle.X25519
import io.github.acar_black_box.app.recording.CaptureMode
import io.github.acar_black_box.app.recording.HpkeSegmentSealer
import io.github.acar_black_box.app.recording.SegmentHeader
import java.io.File
import java.time.Instant
import java.util.UUID

// Arguments: private key hex file, content file, output file.
fun main(args: Array<String>) {
    val publicKey = X25519.publicFromPrivate(File(args[0]).readText().trim().hexToByteArray())
    val header = SegmentHeader(
        recordingId = UUID.fromString("5f0c8a52-3d6e-4b1a-9c27-8e4f1d2b6a90"),
        index = 7,
        capturedAt = Instant.ofEpochMilli(1_772_355_614_250),
        mode = CaptureMode.Video,
    )
    File(args[2]).writeBytes(HpkeSegmentSealer(publicKey).seal(header, File(args[1]).readBytes()))
}
```

```kotlin
// à la fin de tools/build.gradle.kts
val sealFixture by tasks.registering(JavaExec::class) {
    classpath = sourceSets.main.get().runtimeClasspath
    mainClass = "io.github.acar_black_box.tools.SealFixtureKt"
    args(layout.projectDirectory.file("dev-key/development-private-key.hex").asFile.absolutePath,
        "/chemin/vers/app-segment.mp4", "/chemin/vers/app-segment.bin")
}
```

    ./gradlew :tools:sealFixture
