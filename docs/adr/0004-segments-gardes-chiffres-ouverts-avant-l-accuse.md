# Segments gardés tels que reçus, mais ouverts avant l'Accusé de réception

Le serveur garde chaque Segment tel que le téléphone l'a envoyé, chiffré, octet pour octet, et ne le déchiffre qu'au moment de le lire. Avant de donner l'Accusé de réception, il l'ouvre pourtant en mémoire avec sa clé privée et le refuse s'il n'y arrive pas : le téléphone efface un Segment dès qu'il reçoit l'Accusé, donc accuser réception d'un Segment illisible (bug de chiffrement, en-tête altéré en HTTP simple) le perdrait pour de bon. Garder le Segment chiffré ne protège presque rien, puisque la clé est dans la base à côté (ADR 0003). Mais le hash de l'Accusé reste celui du fichier gardé, ce qui permet de montrer plus tard qu'il n'a pas changé depuis sa réception. Et une copie des seuls Segments, sans la base, reste illisible. Nous avons écarté le stockage du MP4 en clair, plus simple à recoller, pour ces deux raisons.

## Conséquences

- Lire ou exporter un Enregistrement (#11, #12) passe par un déchiffrement ; aucun fichier en clair n'est écrit dans le dossier de données.
- Un Segment déjà reçu ne change jamais : un envoi différent pour le même numéro est refusé, pas substitué.
