# Fichiers statiques

Servis tels quels sous `/static/`, et intégrés au binaire.

## hls.js

`hls.light.min.js` est hls.js 1.7.5 (version « light » : lecture HLS sans sous-titres, pistes son alternatives ni DRM), copié de `dist/` du paquet npm `hls.js@1.7.5` (sha1 du paquet `43ac4c1ee623f1641b59fb9adc43423ea5e11038`). Sa licence Apache-2.0 est `hls.js-LICENSE`. Il n'est jamais chargé depuis un CDN, pour que la lecture marche derrière un tunnel sans accès à Internet (ADR 0005).

Pour le mettre à jour, dans un dossier vide :

    npm pack hls.js@1
    tar xzf hls.js-*.tgz
    cp package/dist/hls.light.min.js package/LICENSE <ce dossier>/   # LICENSE devient hls.js-LICENSE

puis mettre à jour la version ci-dessus et vérifier la lecture à la main (voir le ticket #11).
