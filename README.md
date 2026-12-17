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

## Instalar e atualizar

No Linux x86_64, o mesmo comando instala e atualiza:

```bash
curl -fsSL https://raw.githubusercontent.com/byjuliocesa/comms-hub/main/install.sh | sh
```

Ele baixa a última release, confere o sha256, põe o binário em `~/.local/bin/comms` e cria o serviço
systemd do usuário `comms-hub`, que só ouve em `127.0.0.1:4420`. Se o hub já estiver instalado, troca o
binário e reinicia o serviço se ele estiver rodando; o arquivo do serviço e os dados ficam como estão.

```bash
comms version    # versão instalada
```

Depois de instalar, defina o dono com `comms owner` e ligue um número com `comms account add`, nesta ordem:
sem dono, o hub não sobe com uma conta de roteamento. Cada push na `main` publica uma release nova se os testes passarem.

## Uso

Compilando do código; com o hub instalado, use `comms` no lugar de `./bin/comms`.

```bash
go build -o bin/comms ./cmd/comms
./bin/comms account add agente                                # liga um número que roteia (mostra o QR)
./bin/comms account add pessoal --mode archive                # liga um número só para guardar
./bin/comms account list                                      # contas, números e mensagens guardadas
./bin/comms owner 5571999999999                               # só o dono manda comandos
./bin/comms system add orla --account agente --tag Orla --url http://127.0.0.1:4410/hub
./bin/comms rule add 5571900000000 --system orla --label Work # um número vai a um sistema como [Work]
./bin/comms contact add 5571900000000 --system orla           # deixa o sistema escrever primeiro a esse número
./bin/comms news agente orla                                  # quem recebe mensagens de outras pessoas
./bin/comms export pessoal --minhas > minhas.jsonl            # o que o próprio número escreveu
./bin/comms status
./bin/comms serve                                             # roda o hub com todas as contas
```

Dados ficam em `~/.local/share/comms-hub` (ou `$COMMS_DATA`), legíveis só pelo dono:
`hub.db` e uma chave por conta em `accounts/<conta>.db`.

## Contas

Cada número de WhatsApp é uma conta, num de dois modos:

| Modo | O que faz |
|---|---|
| `route` | Roteia: o dono fala com os sistemas pela tag ou pelo reply; outras pessoas viram notícia. Aceita sistemas. |
| `archive` | Só guarda o que passa pelo número, inclusive o que o próprio número escreve, grupos e o histórico que o celular manda ao parear. Nunca responde e não aceita sistemas. |

Isolamento: cada sistema, regra, mensagem e envio pertence a uma conta. Um sistema só escreve pelo
número da conta dele e só cita mensagens que essa conta recebeu. Conta de arquivo não tem sistemas,
então nenhum sistema lê as mensagens dela. `comms account rm <conta> --confirmar` desliga o aparelho
no celular e apaga as mensagens guardadas da conta.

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
- `{"text": "...", "to": "<número>"}` escreve a um contato que o dono autorizou com `comms contact add`, sem a tag.
  No máximo 30 mensagens por hora e 150 por dia a cada contato; acima disso, `429`. Sem autorização, `403`.
  `comms contact rm` corta na hora.
- Erros: `401` token, `400` corpo, `404` `reply_to` desconhecido, `409` dono sem endereço,
  `503` WhatsApp desconectado, `502` envio recusado.
- `GET /v1/health` diz se o WhatsApp está conectado: com o token, o da conta do sistema; sem token, se alguma conta de roteamento está.

## Serviço

```bash
systemctl --user restart comms-hub         # ~/.config/systemd/user/comms-hub.service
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
- [x] várias contas, com modo de arquivo e isolamento
- [ ] (d) saúde e aviso de falha
- [x] (e) migração do Orla

## Segredos

Segredos e bancos ficam fora do repositório (ver `.gitignore`).
