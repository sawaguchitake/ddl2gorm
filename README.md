# ddl2gorm

PostgreSQL の DDL（`CREATE TABLE` / `ALTER TABLE ... ADD CONSTRAINT` / `CREATE INDEX` / `COMMENT ON`）から、GORM 用の Go エンティティ構造体を生成する CLI ツールです。

- CockroachDB ベースの Go パーサを利用（cgo 不要）
- DDL は `;` で statement 分割して処理（巨大なスキーマでも扱いやすい）
- `COMMENT ON` を Go フィールドのコメントとして反映
- `CHECK` 制約は生成物にコメントとして保持

## インストール

```bash
go install ./cmd/ddl2gorm
```

または

```bash
go build ./cmd/ddl2gorm
```

## 使い方

```bash
./ddl2gorm -in ./schema.sql -out ./entity -pkg entity
```

- `-in` は必須です
- `-out` が存在しない場合は作成されます

## 出力例

- テーブルごとに `./entity/<table>.go` を生成
- `TableName()` を実装
- 外部キーから簡易的に関連フィールド（BelongsTo/HasMany/Many2Many）を推定
- `CHECK` 制約は struct 内にコメントとして出力

## 対応している DDL

- `CREATE TABLE`
- `ALTER TABLE ... ADD CONSTRAINT`（主に PK/UK/FK/CHECK）
- `CREATE INDEX` / `CREATE UNIQUE INDEX`
- `COMMENT ON TABLE` / `COMMENT ON COLUMN`

注: `DROP ...` や RLS など、モデル生成に不要な文は基本的にスキップします。

## オプション

### 入出力

- `-in <path>`: 入力 DDL（必須）
- `-out <dir>`: 出力ディレクトリ（既定: `./entity`）
- `-pkg <name>`: 生成する Go パッケージ名（既定: `entity`）

### 生成タグ

- `-emit-json-tag`: 付けたときだけ `json:"..."` タグを出力（既定: 出力しない）
- `-emit-gorm-column-tag`: 付けたときだけ `gorm:"column:<name>;..."` の `column:*` を出力（既定: 出力しない）

`column:*` は Go 側のフィールド名と DB カラム名が素直に対応している場合は不要なことが多いため、デフォルトでは抑制しています。

### 型・nullable の扱い

- `-nullable sqlnull|pointer`（既定: `sqlnull`）
  - `sqlnull`: nullable カラムを `sql.NullString` / `sql.NullTime` 等に
  - `pointer`: nullable カラムを `*T` に
- `-numeric int64|decimal`（既定: `int64`）
- `-json datatypes|raw`（既定: `datatypes`）
- `-array plain|libpq`（既定: `plain`）

#### INTEGER の Go 型

- `INTEGER` は `int32` にマッピングします。
- `-nullable=sqlnull` かつ `INTEGER` が nullable の場合、`sql.NullInt32` 相当の `NullInt32` を生成します（`database/sql` に `sql.NullInt32` が無いため）。

### その他

- `-embed-gorm-model`: `gorm.Model` を埋め込みます

## 既知の制限

- DDL パーサの都合で PostgreSQL の一部構文は正規化してから解析します（例: `GENERATED ... AS IDENTITY` をモデル抽出に不要な範囲で簡易変換）。
- `CHECK` 制約は GORM のタグに直接落とさず、生成物にコメントとして保持します。

## 開発

```bash
go test ./cmd/ddl2gorm
```

## ライセンス

社内/個人プロジェクト向けのため未記載です。必要なら追記してください。
