CREATE TABLE project_knowledge_indexes (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    revision_id text NOT NULL,
    owner_id text,
    workspace_id text,
    checkpoint_id text,
    source_id text NOT NULL,
    kinds text[] NOT NULL,
    indexer_version text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,project_id,workspace_id,checkpoint_id) REFERENCES workspace_checkpoints(tenant_id,project_id,workspace_id,id),
    CHECK ((workspace_id IS NULL)=(checkpoint_id IS NULL) AND (workspace_id IS NULL OR owner_id IS NOT NULL))
);
CREATE INDEX knowledge_scope ON project_knowledge_indexes(tenant_id,project_id,revision_id,workspace_id,checkpoint_id);

CREATE TABLE project_knowledge_entries (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    index_id text NOT NULL,
    id text NOT NULL,
    source_id text NOT NULL,
    source_revision_id text NOT NULL,
    path text NOT NULL,
    content_sha256 text NOT NULL CHECK (content_sha256 ~ '^[a-f0-9]{64}$'),
    source_type text NOT NULL CHECK (source_type IN ('source_code','documentation','dependency_manifest','test_result','task_record')),
    line_start integer NOT NULL CHECK (line_start>0),
    line_end integer NOT NULL CHECK (line_end>=line_start),
    excerpt text NOT NULL CHECK (length(excerpt)<=16384),
    PRIMARY KEY (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,index_id) REFERENCES project_knowledge_indexes(tenant_id,project_id,id) ON DELETE CASCADE
);
CREATE INDEX knowledge_entries_index ON project_knowledge_entries(tenant_id,project_id,index_id,path,line_start);
