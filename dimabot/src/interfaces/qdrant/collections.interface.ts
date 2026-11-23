/**
 * Collection definitions sent to Qdrant 1.20 when a collection is missing.
 * Field names match the Qdrant REST schema; see `create.collecion.ts`.
 */

/** Where Qdrant keeps a structure: `cached` is preloaded into the page cache, `cold` is read from disk on demand. */
export type QdrantMemoryTier = 'cached' | 'cold' | 'pinned';

export type QdrantVectorDatatype = 'float32' | 'float16' | 'uint8' | 'turbo4' | 'turbo8' | 'turbo16';

export type QdrantStopwordLanguage = 'english' | 'spanish';

export interface IQdrantKeywordIndexSchema {
    type: 'keyword';
    /** Tenant field: Qdrant groups storage by it and builds a graph per value when `payload_m` is set. */
    is_tenant?: boolean;
    memory?: QdrantMemoryTier;
}

export interface IQdrantIntegerIndexSchema {
    type: 'integer';
    lookup?: boolean;
    range?: boolean;
    memory?: QdrantMemoryTier;
}

export interface IQdrantTextIndexSchema {
    type: 'text';
    tokenizer?: 'word' | 'whitespace' | 'prefix' | 'multilingual';
    lowercase?: boolean;
    stopwords?: { languages: QdrantStopwordLanguage[] };
    /** BM25 ranking over this field (`query: { text }` with `using: <field>`). */
    scoring?: { type: 'bm25' };
    memory?: QdrantMemoryTier;
}

export type QdrantPayloadIndexSchema = IQdrantKeywordIndexSchema | IQdrantIntegerIndexSchema | IQdrantTextIndexSchema;

export interface IQdrantCollectionIndexOptions {
    field_name: string;
    field_schema: QdrantPayloadIndexSchema;
}

export interface IQdrantCollectionOptions {
    collection_name: string;
    vectors: {
        size: number;
        distance: 'Cosine' | 'Euclid' | 'Dot';
        datatype?: QdrantVectorDatatype;
        memory?: QdrantMemoryTier;
    };
    hnsw_config?: {
        /** 0 disables the collection-wide graph; `payload_m` still builds one graph per tenant value. */
        m?: number;
        payload_m?: number;
    };
    quantization_config?: {
        scalar?: {
            type?: 'int8';
            quantile?: number;
            always_ram?: boolean;
        };
    };
    /** Created right after the collection and before any data, so per-tenant graphs can be built. */
    payload_indexes: IQdrantCollectionIndexOptions[];
}
