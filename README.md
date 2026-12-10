# comms-hub

Hub pessoal de comunicação: fica entre uma pessoa e vários sistemas próprios.
Conecta canais de mensagem (WhatsApp primeiro) e roteia o que chega para o sistema certo.
O hub não interpreta o conteúdo: só roteia.

## Status

Etapas (a), (b) e (c) prontas: canal WhatsApp, cadastro de sistemas, roteamento, fila de entrega com novas
tentativas e API para os sistemas escreverem ao dono. Falta: aviso de falha (d) e migração do Orla (e).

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
- `label`: presente quando a mensagem veio de um remetente com regra (`comms rule add`); o texto começa com `[label]`.
- `id` é estável: o sistema deve ignorar um `id` que já recebeu.
- Qualquer `2xx` confirma. Outra resposta ou falta de resposta gera nova tentativa: 5 s, 10 s, 20 s... até 10 min, no máximo 10 vezes.
- Campos novos podem aparecer; ignore os desconhecidos. Mudar ou tirar campo exige versão nova.

### Sistema escrevendo ao dono

`POST http://127.0.0.1:4420/v1/send` com `Authorization: Bearer <token>`:

```json
{"text": "build quebrou"}
```

- O hub põe a tag na frente (`[Orla] build quebrou`) e devolve `{"id": "3EB0..."}`.
- Quando o dono responder citando essa mensagem, o evento chega ao sistema com `reply_to` igual a esse `id`.
- `{"text": "...", "reply_to": "whatsapp:<id>"}` responde, citando, uma mensagem recebida (ex.: uma notícia).
- Erros: `401` token, `400` corpo, `404` `reply_to` desconhecido, `409` dono sem endereço,
  `503` WhatsApp desconectado, `502` envio recusado.
- `GET /v1/health` diz se o WhatsApp está conectado.

## Serviço

```bash
systemctl --user enable --now comms-hub    # ~/.config/systemd/user/comms-hub.service
journalctl --user -u comms-hub -f          # log, sem conteúdo de mensagem
```

## Desenvolvimento

```bash
go test ./...
```

## Etapas

- [x] (a) contrato de canal e canal de eco para testes
- [x] (a) CLI `comms` com pareamento por QR
- [x] (a) canal WhatsApp: eco validado de ponta a ponta
- [x] (b) cadastro de sistemas e roteamento
- [x] (c) envio dos sistemas para a pessoa
- [ ] (d) saúde e aviso de falha
- [ ] (e) migração do Orla

## Segredos

Segredos e bancos ficam fora do repositório (ver `.gitignore`).
