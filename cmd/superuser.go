package cmd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/fatih/color"
	"github.com/pocketbase/ozzo-validation/v4/is"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// NewSuperuserCommand creates and returns new command for managing
// superuser accounts (create, update, upsert, delete).
func NewSuperuserCommand(app core.App) *cobra.Command {
	command := &cobra.Command{
		Use:   "superuser",
		Short: "Manage superusers",
	}

	command.AddCommand(superuserUpsertCommand(app))
	command.AddCommand(superuserCreateCommand(app))
	command.AddCommand(superuserUpdateCommand(app))
	command.AddCommand(superuserDeleteCommand(app))
	command.AddCommand(superuserOTPCommand(app))
	command.AddCommand(superuserIPsCommand(app))

	return command
}

func superuserUpsertCommand(app core.App) *cobra.Command {
	command := &cobra.Command{
		Use:          "upsert",
		Example:      "superuser upsert test@example.com 1234567890",
		Short:        "Creates, or updates if email exists, a single superuser",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) != 2 {
				return errors.New("missing email and password arguments")
			}

			if args[0] == "" || is.EmailFormat.Validate(args[0]) != nil {
				return errors.New("missing or invalid email address")
			}

			superusersCol, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
			if err != nil {
				return fmt.Errorf("failed to fetch %q collection: %w", core.CollectionNameSuperusers, err)
			}

			superuser, err := app.FindAuthRecordByEmail(superusersCol, args[0])
			if err != nil {
				superuser = core.NewRecord(superusersCol)
			}

			superuser.SetEmail(args[0])
			superuser.SetPassword(args[1])

			if err := app.Save(superuser); err != nil {
				return fmt.Errorf("failed to upsert superuser account: %w", err)
			}

			color.Green("Successfully saved superuser %q!", superuser.Email())
			provisionInitialOwnerKit(command, app)
			return nil
		},
	}

	return command
}

func superuserCreateCommand(app core.App) *cobra.Command {
	var passwordStdin bool
	command := &cobra.Command{
		Use:          "create EMAIL [PASSWORD]",
		Example:      "superuser create you@example.com",
		Short:        "Creates a new superuser; omit the password for a hidden prompt",
		SilenceUsage: true,
		Args:         cobra.RangeArgs(1, 2),
		RunE: func(command *cobra.Command, args []string) error {
			if args[0] == "" || is.EmailFormat.Validate(args[0]) != nil {
				return errors.New("missing or invalid email address")
			}

			password, err := readSuperuserCreatePassword(command, args, passwordStdin)
			if err != nil {
				return err
			}

			superusersCol, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
			if err != nil {
				return fmt.Errorf("failed to fetch %q collection: %w", core.CollectionNameSuperusers, err)
			}

			superuser := core.NewRecord(superusersCol)
			superuser.SetEmail(args[0])
			superuser.SetPassword(password)

			if err := app.Save(superuser); err != nil {
				return fmt.Errorf("failed to create new superuser account: %w", err)
			}

			color.Green("Successfully created new superuser %q!", superuser.Email())
			provisionInitialOwnerKit(command, app)
			return nil
		},
	}
	command.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Read one password line from non-interactive stdin instead of argv")
	return command
}

func readSuperuserCreatePassword(command *cobra.Command, args []string, passwordStdin bool) (string, error) {
	if len(args) == 2 {
		if passwordStdin {
			return "", errors.New("do not combine --password-stdin and a password argument")
		}
		return args[1], nil // retained for existing automation; not recommended
	}

	in := command.InOrStdin()
	file, isFile := in.(*os.File)
	isTerminal := isFile && term.IsTerminal(int(file.Fd()))
	if passwordStdin {
		if isTerminal {
			return "", errors.New("omit --password-stdin to enter the password securely in your terminal")
		}
		const maxInput = 1024
		line, err := bufio.NewReaderSize(in, maxInput+1).ReadSlice('\n')
		defer clear(line)
		if (err != nil && !errors.Is(err, io.EOF)) || len(line) > maxInput {
			return "", errors.New("could not read a password from stdin")
		}
		return string(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))), nil
	}
	if !isTerminal {
		return "", errors.New("enter the password in a terminal or feed it from a secure source with --password-stdin")
	}

	read := func(label string) ([]byte, error) {
		fmt.Fprint(command.OutOrStdout(), label)
		password, err := term.ReadPassword(int(file.Fd()))
		fmt.Fprintln(command.OutOrStdout())
		return password, err
	}
	password, err := read("Password: ")
	defer clear(password)
	if err != nil {
		return "", errors.New("could not read the password from the terminal")
	}
	confirmed, err := read("Confirm password: ")
	defer clear(confirmed)
	if err != nil {
		return "", errors.New("could not read the password confirmation")
	}
	if !bytes.Equal(password, confirmed) {
		return "", errors.New("passwords did not match")
	}
	return string(password), nil
}

func superuserUpdateCommand(app core.App) *cobra.Command {
	command := &cobra.Command{
		Use:          "update",
		Example:      "superuser update test@example.com 1234567890",
		Short:        "Changes the password of a single superuser",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) != 2 {
				return errors.New("missing email and password arguments")
			}

			if args[0] == "" || is.EmailFormat.Validate(args[0]) != nil {
				return errors.New("missing or invalid email address")
			}

			superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, args[0])
			if err != nil {
				return fmt.Errorf("superuser with email %q doesn't exist", args[0])
			}

			superuser.SetPassword(args[1])

			if err := app.Save(superuser); err != nil {
				return fmt.Errorf("failed to change superuser %q password: %w", superuser.Email(), err)
			}

			color.Green("Successfully changed superuser %q password!", superuser.Email())
			return nil
		},
	}

	return command
}

func superuserDeleteCommand(app core.App) *cobra.Command {
	command := &cobra.Command{
		Use:          "delete",
		Example:      "superuser delete test@example.com",
		Short:        "Deletes an existing superuser",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 0 || args[0] == "" || is.EmailFormat.Validate(args[0]) != nil {
				return errors.New("invalid or missing email address")
			}

			superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, args[0])
			if err != nil {
				color.Yellow("superuser %q is missing or already deleted", args[0])
				return nil
			}

			if err := app.Delete(superuser); err != nil {
				return fmt.Errorf("failed to delete superuser %q: %w", superuser.Email(), err)
			}

			color.Green("Successfully deleted superuser %q!", superuser.Email())
			return nil
		},
	}

	return command
}

func superuserOTPCommand(app core.App) *cobra.Command {
	command := &cobra.Command{
		Use:          "otp",
		Example:      "superuser otp test@example.com",
		Short:        "Creates a new OTP for the specified superuser",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 0 || args[0] == "" || is.EmailFormat.Validate(args[0]) != nil {
				return errors.New("invalid or missing email address")
			}

			superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, args[0])
			if err != nil {
				return fmt.Errorf("superuser with email %q doesn't exist", args[0])
			}

			if !superuser.Collection().OTP.Enabled {
				return errors.New("OTP auth is not enabled for the _superusers collection")
			}

			pass := security.RandomStringWithAlphabet(superuser.Collection().OTP.Length, "1234567890")

			otp := core.NewOTP(app)
			otp.SetCollectionRef(superuser.Collection().Id)
			otp.SetRecordRef(superuser.Id)
			otp.SetPassword(pass)

			err = app.Save(otp)
			if err != nil {
				return fmt.Errorf("failed to create OTP: %w", err)
			}

			color.New(color.BgGreen, color.FgBlack).Printf("Successfully created OTP for superuser %q:", superuser.Email())
			color.Green("\n├─ Id:    %s", otp.Id)
			color.Green("├─ Pass:  %s", pass)
			color.Green("└─ Valid: %ds\n\n", superuser.Collection().OTP.Duration)
			return nil
		},
	}

	return command
}

func superuserIPsCommand(app core.App) *cobra.Command {
	command := &cobra.Command{
		Use:          "ips",
		Example:      "superuser ips 127.0.0.1 10.0.0.0/24",
		Short:        "Updates the superuser IPs whitelist setting (the IPs/subnets arguments must be space separated; leave empty to clear the whitelist restriction)",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			settings := app.Settings()
			settings.SuperuserIPs = args

			if err := app.Save(settings); err != nil {
				return err
			}

			if len(args) == 0 {
				color.Green("Successfully cleared SuperuserIPs setting!")
			} else {
				color.New(color.BgGreen, color.FgBlack).Println("Successfully updated SuperuserIPs setting:")
				superuserIPs := app.Settings().SuperuserIPs
				for i, ip := range superuserIPs {
					if i == len(superuserIPs)-1 {
						color.Green("└─ %s", ip)
					} else {
						color.Green("├─ %s", ip)
					}
				}
			}

			return nil
		},
	}

	return command
}

func provisionInitialOwnerKit(command *cobra.Command, app core.App) {
	setup, ok := core.GetStartupRecovery(app).(interface {
		InitialOwnerSetup(context.Context, io.Writer) error
	})
	if ok {
		if err := setup.InitialOwnerSetup(command.Context(), command.OutOrStdout()); err != nil {
			fmt.Fprintln(command.OutOrStdout(), "Superuser was saved. The initial recovery kit could not be provisioned. Use the local recovery setup command.")
		}
	}
}
