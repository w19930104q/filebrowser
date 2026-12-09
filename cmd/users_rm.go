package cmd

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
)

func init() {
	usersCmd.AddCommand(usersRmCmd)
}

var usersRmCmd = &cobra.Command{
	Use:   "rm <id|username>",
	Short: "Delete a user by username or id",
	Long:  `Delete a user by username or id`,
	Args:  cobra.ExactArgs(1),
	RunE: withStore(func(_ *cobra.Command, args []string, st *store) error {
		username, id := parseUsernameOrID(args[0])
		target := interface{}(id)
		if username != "" {
			target = username
		}

		server, err := st.Settings.GetServer()
		if err != nil {
			return err
		}

		// The CLI process does not own the running server's in-memory upload
		// sessions; the HTTP delete path passes its upload cache. This still
		// removes all persisted shares and the user record, and therefore
		// invalidates every existing JWT on the next authenticated request.
		err = st.DeleteUser(
			context.Background(),
			server.Root,
			server.FollowExternalSymlinks,
			target,
			nil,
		)
		if err != nil {
			return err
		}
		fmt.Println("user deleted successfully")
		return nil
	}, storeOptions{}),
}
