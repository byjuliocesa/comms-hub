# comms-hub

Hub pessoal de comunicação: fica entre uma pessoa e vários sistemas próprios.
Conecta canais de mensagem (WhatsApp primeiro) e roteia o que chega para o sistema certo.
O hub não interpreta o conteúdo: só roteia.

## Status

Etapas (a) e (b) prontas: canal WhatsApp, cadastro de sistemas, roteamento e fila de entrega com novas tentativas.
Falta: envio dos sistemas para o dono (c), aviso de falha (d) e migração do Orla (e).

## Roteamento de entrada (planejado)

1. Reply a uma mensagem enviada por um sistema vai para esse sistema.
2. Mensagem que começa com uma tag cadastrada (ex.: `[Nome]`) vai para ele.
3. Sem reply e sem tag, o hub pede a tag.

Só o dono manda comandos. Mensagens de outras pessoas viram notícia, nunca ordem.

## Uso

```bash
go build -o bin/comms ./cmd/comms
./bin/comms pair whatsapp                                     # mostra o QR; escaneie no celular
./bin/comms owner 5571999999999                               # só o dono manda comandos
./bin/comms system add orla --tag Orla --url http://127.0.0.1:4410/hub   # mostra o token uma vez
./bin/comms system list
./bin/comms news orla                                         # quem recebe mensagens de outras pessoas
./bin/comms status                                            # pareamento, dono, sistemas e fila
./bin/comms serve                                             # roda o hub
```

Dados (chaves do WhatsApp e `hub.db`) ficam em `~/.local/share/comms-hub` ou em `$COMMS_DATA`, legíveis só pelo dono.

## Contrato com os sistemas (versão 1)

O hub faz `POST` no endereço do sistema com `Authorization: Bearer <token>` e `X-Comms-Version: 1`:

```json
{
  "version": 1,
  "type": "message",
  "id": "whatsapp:3EB0...",
  "kind": "command",
  "channel": "whatsapp",
  "from": "5571999999999",
  "chat": "5571999999999@s.whatsapp.net",
  "text": "texto sem a tag",
  "reply_to": "",
  "attachments": [],
  "received_at": "2026-12-09T18:00:00Z"
}
```

- `kind`: `command` vem do dono; `news` vem de outra pessoa e nunca é ordem.
- `id` é estável: o sistema deve ignorar um `id` que já recebeu.
- Qualquer `2xx` confirma. Outra resposta ou falta de resposta gera nova tentativa: 5 s, 10 s, 20 s... até 10 min, no máximo 10 vezes.
- Campos novos podem aparecer; ignore os desconhecidos. Mudar ou tirar campo exige versão nova.

## Desenvolvimento

```bash
go test ./...
```

## Etapas

- [x] (a) contrato de canal e canal de eco para testes
- [x] (a) CLI `comms` com pareamento por QR
- [x] (a) canal WhatsApp: eco validado de ponta a ponta
- [x] (b) cadastro de sistemas e roteamento
- [ ] (c) envio dos sistemas para a pessoa
- [ ] (d) saúde e aviso de falha
- [ ] (e) migração do Orla

## Segredos

Segredos e bancos ficam fora do repositório (ver `.gitignore`).
