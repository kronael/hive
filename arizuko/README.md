# hive for arizuko

Install the `ship` skill and `crane` in the folder that will deploy apps.
Set `folder` to that folder, `source` to this package's absolute path, and
`D` to the hive domain. Use the same arizuko instance for all commands.

```sh
arizuko package add -g "$folder" "$source"
```

Copy [the connector block](connector.toml) into `<data_dir>/connectors.toml`.
Set its URL to `https://<D>/mcp` and restart routd.

## Credentials and grants

Use an arizuko instance that supports `--aud` on bearer minting and refuses
bearers with an audience on its own Go receivers. See arizuko bug L481.

Mint separate tokens. For each `secret set`, use the `token:` value printed
by the preceding command.

```sh
arizuko token issue bearer "$folder" --aud "$D" --scope jobs:write --ttl 720h
arizuko secret set "$folder" HIVE_TOKEN --value "$job_token"
arizuko token issue bearer "$folder" --aud "$D" --scope images:write --ttl 720h
arizuko secret set "$folder" HIVE_PUSH_TOKEN --value "$push_token"
```

Give each folder with hive grants its own `HIVE_TOKEN`. Secret lookup falls
back through ancestors to `root`, so a missing secret can give a folder
its ancestor's hive identity. Reserve `HIVE_TOKEN` for folder secrets. User
secrets take precedence in the connector.

Deny shell access to the job token even if the folder holds `shell:env:*`.

```sh
arizuko group grant "folder:$folder" "$folder" shell:env:HIVE_TOKEN --effect deny
```

For a deployer, allow the push token and the five tools.

```sh
for tool in job_run job_list job_kill job_logs ssh_cert
do
    arizuko group grant "folder:$folder" "$folder" "mcp:hive_$tool"
done
arizuko group grant "folder:$folder" "$folder" shell:env:HIVE_PUSH_TOKEN
```

For read-only access, keep the job token deny and deny the push token too.
Ensure the two grants below are the folder's only effective hive tool grants.
The connector still uses a token with `jobs:write`.

```sh
arizuko group grant "folder:$folder" "$folder" shell:env:HIVE_PUSH_TOKEN --effect deny
arizuko group grant "folder:$folder" "$folder" mcp:hive_job_list
arizuko group grant "folder:$folder" "$folder" mcp:hive_job_logs
```

## Routes and egress

Save this row as `hive-keys.yml` and run `arizuko apply hive-keys.yml`. Set hive's
`HIVE_JWKS_URL` to `https://<instance-host>/v1/keys`.

```yaml
proxyd_routes:
  - path: /v1/keys
    backend: http://authd:8080
    auth: public
```

Set `base_registry` to the base image's registry hostname.

```sh
arizuko network allow "$folder" "$D"
arizuko network allow "$folder" "$base_registry"
```

Allow any separate hosts the base registry uses for auth or blobs.
