# comms-hub

Hub pessoal de comunicação: fica entre uma pessoa e vários sistemas próprios.
Conecta canais de mensagem (WhatsApp primeiro) e roteia o que chega para o sistema certo.
O hub não interpreta o conteúdo: só roteia.

## Status

Etapa (a) em andamento: canal WhatsApp (pareamento por QR e eco ao dono) e canal de eco para testes.
Ainda sem fila, sem cadastro de sistemas e sem API.

## Roteamento de entrada (planejado)

1. Reply a uma mensagem enviada por um sistema vai para esse sistema.
2. Mensagem que começa com uma tag cadastrada (ex.: `[Nome]`) vai para ele.
3. Sem reply e sem tag, o hub pede a tag.

Só o dono manda comandos. Mensagens de outras pessoas viram notícia, nunca ordem.

## Uso

```bash
go build -o bin/comms ./cmd/comms
./bin/comms pair whatsapp                  # mostra o QR; escaneie no celular
./bin/comms status                         # pareado ou não
./bin/comms serve --owner 5571999999999    # responde ao dono com o próprio texto
```

Dados (chaves do WhatsApp) ficam em `~/.local/share/comms-hub` ou em `$COMMS_DATA`.

## Desenvolvimento

```bash
go test ./...
```

## Etapas

- [x] (a) contrato de canal e canal de eco para testes
- [x] (a) CLI `comms` com pareamento por QR (não testado com celular ainda)
- [ ] (a) canal WhatsApp: eco validado de ponta a ponta
- [ ] (b) cadastro de sistemas e roteamento
- [ ] (c) envio dos sistemas para a pessoa
- [ ] (d) saúde e aviso de falha
- [ ] (e) migração do Orla

## Segredos

Segredos e bancos ficam fora do repositório (ver `.gitignore`).
