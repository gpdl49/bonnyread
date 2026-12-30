-- Create "import_ops" table
CREATE TABLE "import_ops" ("id" character varying NOT NULL, "owner" character varying NOT NULL, "plan" jsonb NOT NULL, "state" character varying NOT NULL, "evidence" jsonb NULL, PRIMARY KEY ("id"));
-- Create index "importop_owner" to table: "import_ops"
CREATE INDEX "importop_owner" ON "import_ops" ("owner");
-- Create index "importop_state" to table: "import_ops"
CREATE INDEX "importop_state" ON "import_ops" ("state");
