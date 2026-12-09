# HTTP accepté, chiffrement du transport délégué

Le serveur ne fait pas de TLS et n'embarque pas de reverse proxy : il écoute en HTTP simple, et ce mode est pleinement supporté, pas un mode dégradé ni signalé par un avertissement. L'Hébergeur choisit lui-même comment le serveur est joint : par une IP et un port à travers un tunnel chiffré (Tailscale, WireGuard…), ou derrière son propre reverse proxy HTTPS. Nous avons écarté un Caddy fourni dans le Compose parce qu'il impose un nom de domaine public et des ports 80/443 ouverts, ce que beaucoup d'installations (NAS, réseau privé virtuel) n'ont pas ou ne veulent pas.

## Conséquences

- Rien côté serveur ne doit supposer HTTPS : le cookie de session ne porte `Secure` que si la requête arrive en HTTPS (directement ou d'après un proxy de confiance) ; précisé par l'ADR 0002 : `X-Forwarded-Proto` suffit, sans proxy déclaré.
- L'adresse du serveur peut être `http://<ip>:<port>` ; l'app Android doit l'accepter (trafic en clair autorisé) et tout ce qui l'affiche ou l'analyse ne doit pas supposer un nom de domaine.
- Ne pas ajouter de refus du HTTP ni d'avertissement « non sécurisé » sans revoir cette décision.
