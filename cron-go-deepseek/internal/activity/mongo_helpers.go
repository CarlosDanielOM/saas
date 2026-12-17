package activity

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

// CloseCursor closes a query cursor with a short independent deadline so a
// canceled pass context cannot leave a server-side cursor open.
func CloseCursor(cursor *mongo.Cursor) {
	if cursor == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = cursor.Close(closeCtx)
}
