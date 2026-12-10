# Une clé de chiffrement par serveur, en clair dans le dossier de données

Le serveur a une seule paire de clés HPKE (X25519), générée à son premier démarrage et rangée dans sa base, dans le dossier de données ; tous les Appareils chiffrent leurs Segments pour cette même clé publique (ADR 0002 de l'app). La clé privée n'est protégée par aucune phrase de passe : il faudrait la saisir à chaque redémarrage, ce qui casserait un conteneur qui redémarre seul, et l'Hébergeur, qui peut la lire, a de toute façon la main sur tout le reste. Nous avons écarté une clé par Appareil : le serveur aurait détenu toutes les clés privées quand même, et la Révocation n'a pas besoin de toucher aux clés.

## Conséquences

- Perdre le dossier de données rend illisibles les Segments pas encore déchiffrés, y compris ceux encore en attente sur les téléphones : le sauvegarder est la seule protection, et le README doit le dire.
- Qui saisit le dossier de données (ou une sauvegarde) peut lire tous les Segments. La confidentialité côté serveur repose sur la machine de l'Hébergeur, pas sur ACAR.
- La clé publique est mise dans le QR code d'Appairage, pas seulement dans la réponse HTTP : en HTTP simple (ADR 0001), un intermédiaire ne peut ainsi pas substituer la sienne.
- Pas de rotation de clé : en changer obligerait à refaire l'Appairage de tous les Appareils.
