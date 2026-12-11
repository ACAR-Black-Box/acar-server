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

# MP4 de Segments, pour la lecture

Des MP4 tels que les Segments en contiennent, faits avec ffmpeg 5.1 et lus par les tests de lecture (`playback_test.go`) :

- `av-0.mp4`, `av-1.mp4`, `av-2.mp4` : trois Segments consécutifs d'environ 2 s, vidéo H.264 64×48 à 10 images/s et son AAC mono, coupés comme le fait l'app : sur une image clé, le son du Segment suivant commençant juste après, décalé par une édition vide ;
- `audio.mp4` : un Segment en mode Audio, du son AAC seul ;
- `rotated.mp4` : un Segment vidéo tourné à 90° par la matrice de sa piste.

Pour les refaire, dans un dossier vide :

    ffmpeg -f lavfi -i testsrc=s=64x48:r=10:d=6.1 -f lavfi -i sine=f=440:r=44100:d=6.1 \
      -c:v libx264 -profile:v baseline -pix_fmt yuv420p -g 20 -keyint_min 20 -sc_threshold 0 \
      -c:a aac -b:a 32k -ac 1 full.mp4
    ffmpeg -i full.mp4 -map 0 -c copy -f segment -segment_time 2 -reset_timestamps 1 -segment_format mp4 av-%d.mp4
    rm av-3.mp4
    ffmpeg -f lavfi -i sine=f=440:r=44100:d=2 -c:a aac -b:a 32k -ac 1 audio.mp4
    ffmpeg -f lavfi -i testsrc=s=64x48:r=10:d=2 -c:v libx264 -profile:v baseline -pix_fmt yuv420p -g 20 -an upright.mp4
    ffmpeg -i upright.mp4 -c copy -metadata:s:v:0 rotate=90 rotated.mp4

Les tests lisent leurs durées et leurs boîtes : après les avoir refaits, vérifier que `go test ./...` passe encore.
