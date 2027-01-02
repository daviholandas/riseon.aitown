# ADR-0019 — Banco SQLite para o estado da fábrica

**Status** Aceita.

## Contexto

O despachante usava arquivos JSON separados no volume `dispatcher-state` (`dispatcher.json`, `projects.json`, `agents.json`, `models.json`, `preparations.json`). Cada mudança reescrevia arquivos inteiros, o histórico ficava limitado a cópias em memória ou rastros de execução, e não havia uma única transação cobrindo tarefas, ajustes e eventos.

## Decisão

- O estado da fábrica fica em um único arquivo SQLite, `factory.db`, aberto em Go puro (`modernc.org/sqlite`, sem cgo), com journal de rollback, `synchronous=FULL`, `foreign_keys=1`, `trusted_schema(0)` e permissão `0600`. O WAL não é usado: o backup do servidor abre o arquivo com o `sqlite3` do sistema, e antes do SQLite 3.51.3 dois programas em um banco WAL podem corrompê-lo.
- Escolhemos SQLite e não PostgreSQL porque o despachante é o único escritor (sob o seu lock de processo) e o nó Bright não precisa operar mais um servidor de banco para o estado pequeno da fábrica.
- `documents` guarda os ajustes e o estado que não pertence a uma tarefa (`state`, `projects`, `agents`, `models`, `preparations`); `tasks` guarda uma linha JSON por tarefa (`owner/repo#number`), gravando na transação apenas o que mudou.
- `history` e `versions` aceitam apenas inserção: triggers do SQLite recusam `UPDATE` e `DELETE`.
- O GitHub continua sendo a fonte da verdade para código, issues, pull requests e CI. O banco guarda apenas o estado de coordenação da fábrica e nunca guarda credenciais nem segredos.
- Na primeira inicialização, os arquivos JSON antigos são importados uma única vez (registrados em `meta.imported` com seus hashes SHA-256), copiados para `before-database/`, e `dispatcher.json` é substituído por `{"moved_to":"factory.db"}` para que um binário anterior ao banco recuse iniciar sobre o estado movido.
- Antes de aplicar uma migração de esquema em um banco existente, o despachante grava uma cópia consistente em `factory-before-update.db` via `VACUUM INTO`.

## Consequências

- Os backups usam a API online do SQLite (`sqlite3 .backup`) e excluem `-wal`, `-shm` e `-journal`; o teste de restauração e a restauração do nó falham com mensagem clara se `dispatcher.json` tiver o aviso de mudança e `factory.db` estiver ausente, corrompido ou sem `meta.imported`.
- A volta para uma versão anterior à migração do banco é manual: não há reversão automática de imagem nem de estado no Bright, e mudanças feitas após a importação existem apenas em `factory.db`.
- As consultas permanecem locais ao processo do despachante; ferramentas de diagnóstico devem ler snapshots com `mode=ro&immutable=1` para não criar arquivos `-wal`/`-shm`.
