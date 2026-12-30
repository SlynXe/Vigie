# Security

[En français](#en-français)

## Reporting a vulnerability

Please [report it privately](https://github.com/SlynXe/Vigie/security/advisories/new) rather than in a public issue. Vigie is a personal project with no support: there is no guaranteed reply time, and fixes go to the latest release only. It has not been audited.

The protections in place are listed in the [security notes of the README](README.md#security).

## Changing the encryption key

Alert tokens, webhooks, panel keys and agent tokens are encrypted with `VIGIE_KEY`. **Editing `VIGIE_KEY` alone is not enough**: Vigie would no longer be able to read them. It needs the old key once, in a `secret.key` file next to the database.

Back up your data and your `.env` file first. The commands expect `VIGIE_KEY` written without quotes, as `install.sh` does. In the Vigie folder:

    docker compose stop vigie
    sed -n 's/^VIGIE_KEY=//p' .env > secret.key
    chmod 644 secret.key
    docker compose cp secret.key vigie:/data/secret.key
    rm secret.key
    sed -i "s|^VIGIE_KEY=.*|VIGIE_KEY=$(head -c 32 /dev/urandom | base64 | tr -d '\n')|" .env
    docker compose up -d

At start, Vigie encrypts everything again with the new key and deletes `secret.key`. Check that the logs (`docker compose logs vigie`) mention no unreadable secret, and that your alert channels still pass the **Test** button. If something is wrong, restore that backup of the data and of `.env`.

If you never set `VIGIE_KEY`, Vigie already made its own `secret.key`: add `VIGIE_KEY=` followed by a long random text to `.env` and restart, and it moves to the new key by itself.

A new key does not change the webhooks and tokens themselves. If a copy of your database **and** the old key may have leaked, also revoke them where they were created.

## En français

### Signaler une faille

[Signale-la en privé](https://github.com/SlynXe/Vigie/security/advisories/new) plutôt que dans un ticket public. Vigie est un projet personnel sans support : aucun délai de réponse n'est garanti, et les corrections vont seulement dans la dernière version. Elle n'a pas été auditée.

Les protections en place sont décrites dans les [notes de sécurité du README](README.fr.md#sécurité).

### Changer la clé de chiffrement

Les jetons d'alerte, webhooks, clés de panel et jetons d'agent sont chiffrés avec `VIGIE_KEY`. **Modifier seulement `VIGIE_KEY` ne suffit pas** : Vigie ne pourrait plus les lire. Il lui faut l'ancienne clé une fois, dans un fichier `secret.key` à côté de la base.

Sauvegarde d'abord tes données et ton fichier `.env`, puis, dans le dossier de Vigie, lance les commandes ci-dessus (elles attendent une `VIGIE_KEY` écrite sans guillemets, comme le fait `install.sh`). Au démarrage, Vigie rechiffre tout avec la nouvelle clé et supprime `secret.key`. Vérifie que les journaux (`docker compose logs vigie`) ne signalent aucun secret illisible et que le bouton **Tester** de tes moyens d'alerte fonctionne toujours. En cas de problème, restaure cette sauvegarde des données et de `.env`.

Si tu n'as jamais défini `VIGIE_KEY`, Vigie a déjà créé son propre `secret.key` : ajoute `VIGIE_KEY=` suivi d'un long texte aléatoire dans `.env` et relance, elle passe toute seule à la nouvelle clé.

Une nouvelle clé ne change pas les webhooks et jetons eux-mêmes. Si une copie de ta base **et** l'ancienne clé ont pu fuiter, révoque-les aussi là où ils ont été créés.
