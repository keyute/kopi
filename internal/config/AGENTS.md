# internal/config rules

- Add a key only for a setting someone needs to change, with its default in `config.Defaults()`. A flag over a key is a config layer, not a second code path. Limits are constants; only one sized to something outside Kopi becomes a key, when someone hits it.
